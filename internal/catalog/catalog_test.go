package catalog

import (
	"reflect"
	"strings"
	"testing"
)

func TestDetectCardBrand(t *testing.T) {
	cases := map[string]string{
		"":                 "visa",
		"4111111111111111": "visa",
		"378282246310005":  "amex",
		"341111111111111":  "amex",
		"5555555555554444": "mastercard",
		"2223003122003222": "mastercard",
		"6011111111111117": "discover",
		"6445000000000000": "discover",
		"6500000000000000": "discover",
		"3530111333300000": "visa",
		"4111 1111-1111":   "visa",
	}
	for in, want := range cases {
		if got := DetectCardBrand(in); got != want {
			t.Errorf("DetectCardBrand(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseExpiry(t *testing.T) {
	ok := map[string][2]string{
		"10/2029":   {"10", "2029"},
		"10/29":     {"10", "2029"},
		"2029-10":   {"10", "2029"},
		"1-2030":    {"01", "2030"},
		" 3 . 2031": {"03", "2031"},
		"１０/２９":     {"10", "2029"}, // Python \d matches full-width digits
	}
	for in, want := range ok {
		m, y, err := ParseExpiry(in)
		if err != nil || m != want[0] || y != want[1] {
			t.Errorf("ParseExpiry(%q) = %q %q %v", in, m, y, err)
		}
	}
	for _, in := range []string{"", "13/2029", "10/2023", "10/2051", "abc", "10/2029x"} {
		if _, _, err := ParseExpiry(in); err == nil || err.Error() != "expiry must be MM/YYYY (e.g. 10/2029)" {
			t.Errorf("ParseExpiry(%q) err = %v", in, err)
		}
	}
}

func TestSplitCardholderName(t *testing.T) {
	cases := map[string][2]string{
		"":                 {"", ""},
		"Jane":             {"Jane", "Jane"},
		"  Jane   Q  Doe ": {"Jane Q", "Doe"},
		"Mary\tAnn\nSmith": {"Mary Ann", "Smith"},
	}
	for in, want := range cases {
		f, l := SplitCardholderName(in)
		if f != want[0] || l != want[1] {
			t.Errorf("SplitCardholderName(%q) = %q %q", in, f, l)
		}
	}
}

func TestIterCardSourcesAndParseCardLine(t *testing.T) {
	text := "\ufeff# comment\nJane Doe，4111 1111 1111 1111，321，11/2029\n\nJohn Roe\n5555555555554444\n123\n01/2030\n"
	src, err := IterCardSources(text)
	if err != nil || len(src) != 2 || src[0].LineNo != 2 || src[1].LineNo != 4 {
		t.Fatalf("sources %+v %v", src, err)
	}
	if src[1].Raw != "John Roe，5555555555554444，123，01/2030" {
		t.Fatalf("joined %q", src[1].Raw)
	}
	card, err := ParseCardLine(src[0].Raw)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"label": "Visa •••• 1111", "brand": "visa", "cardholder_name": "Jane Doe",
		"cardholder_first": "Jane", "cardholder_last": "Doe", "number": "4111111111111111",
		"cvv": "321", "exp_month": "11", "exp_year": "2029",
	}
	if !reflect.DeepEqual(card, want) {
		t.Fatalf("card %v", card)
	}
	if _, err := IterCardSources("Jane\n4111111111111111\nJane Doe,4111111111111111,321,11/2029"); err == nil || err.Error() != "line 1: incomplete card block" {
		t.Fatalf("incomplete: %v", err)
	}
	if _, err := IterCardSources("a,b"); err == nil || err.Error() != "line 1: expected one field or four comma-separated fields" {
		t.Fatalf("two fields: %v", err)
	}
	for in, msg := range map[string]string{
		"a,b,c":                        "expected 4 fields: 姓名, 卡号, 安全码, MM/YYYY",
		"a,4111,123,10/2029":           "card number must be 13-19 digits",
		"a,4111111111111111,1,10/2029": "security code (CVV) must be 3-4 digits",
		"a,4111111111111111,123,13/29": "expiry must be MM/YYYY (e.g. 10/2029)",
	} {
		if _, err := ParseCardLine(in); err == nil || err.Error() != msg {
			t.Errorf("ParseCardLine(%q) err %v", in, err)
		}
	}
	if m, err := ParseCardLine("# x"); err != nil || len(m) != 0 {
		t.Fatal("comment line")
	}
}

func TestRegionAndCountry(t *testing.T) {
	if RegionSearchQuery("") != "San Jose" || RegionSearchQuery("tokyo") != "Tokyo" ||
		RegionSearchQuery("Japan East (Tokyo)") != "Tokyo" || RegionSearchQuery("Foo ( Bar )") != "Bar" ||
		RegionSearchQuery("Nowhere") != "Nowhere" {
		t.Fatal("region search query")
	}
	if d := CountryDefaults("japan"); d["locale"] != "en-US" || d["timezone"] != "Asia/Tokyo" {
		t.Fatal(d)
	}
	if d := CountryDefaults(""); d["timezone"] != "America/Denver" {
		t.Fatal(d)
	}
	if d := CountryDefaults("Atlantis"); d["locale"] != "en-US" || d["timezone"] != "America/Denver" {
		t.Fatal(d)
	}
}

func TestParseProxyPresets(t *testing.T) {
	if got := ParseProxyPresets(""); !reflect.DeepEqual(got, DefaultProxyPresets) {
		t.Fatal(got)
	}
	got := ParseProxyPresets(`[{"label":" A ","url":"socks5://127.0.0.1:1"},{"id":7,"label":"B"},{"url":"x"}]`)
	want := []map[string]string{
		{"id": "env-1", "label": "A", "url": "socks5://127.0.0.1:1"},
		{"id": "7", "label": "B", "url": ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	got = ParseProxyPresets("A=http://127.0.0.1:1; bad ;B = socks5://127.0.0.1:2")
	want = []map[string]string{
		{"id": "env-1", "label": "A", "url": "http://127.0.0.1:1"},
		{"id": "env-3", "label": "B", "url": "socks5://127.0.0.1:2"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if got := ParseProxyPresets("[not json"); !reflect.DeepEqual(got, DefaultProxyPresets) {
		t.Fatal(got)
	}
}

func TestGenerateAutoPassword(t *testing.T) {
	for _, n := range []int{0, 12, 16, 40} {
		var pw string
		if n == 0 {
			pw = GenerateAutoPassword()
		} else {
			pw = GenerateAutoPassword(n)
		}
		wantLen := map[int]int{0: 16, 12: 12, 16: 16, 40: 32}[n]
		if len(pw) != wantLen {
			t.Fatalf("len %d for %d", len(pw), n)
		}
		if !strings.ContainsAny(pw, asciiUpper) || !strings.ContainsAny(pw, asciiLower) ||
			!strings.ContainsAny(pw, asciiDigits) || !strings.ContainsAny(pw, safeSpecials) ||
			strings.ContainsAny(pw, " `~<>\\") {
			t.Fatalf("rules: %q", pw)
		}
	}
}

func TestCountryDefaultsPassLocaleTimezoneCheck(t *testing.T) {
	for _, c := range Countries {
		if err := CheckLocaleTimezone(c["locale"], c["timezone"]); err != nil {
			t.Errorf("%s: %v", c["name"], err)
		}
	}
	if CheckLocaleTimezone("en-US", "") != nil {
		t.Error("empty timezone must be valid")
	}
	if CheckLocaleTimezone("zh-CN", "") == nil || CheckLocaleTimezone("en-US", "Mars/Base") == nil {
		t.Error("unsupported values must be rejected")
	}
}
