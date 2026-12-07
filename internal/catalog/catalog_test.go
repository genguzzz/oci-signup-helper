package catalog

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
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

// TestPythonParity runs the same inputs through backend/catalog.py and compares the results.
func TestPythonParity(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	_, file, _, _ := runtime.Caller(0)
	repo := filepath.Join(filepath.Dir(file), "..", "..")
	inputs := []string{
		"", "4111111111111111", "  Jane  Doe ", "10/29", "2029.7", "１０/２０３０", "13/2029",
		"Jane Doe,4111111111111111,321,11/2029", "Jane Doe，5555 5555 5555 4444，123，01/30，My Card",
		"X|378282246310005|1234|2031-12", "a;b", "Japan East (Tokyo)", "osaka", "Foo (Bar)",
		"China", "united kingdom", "Narnia", "A=http://127.0.0.1:1;B=", `[{"label":"L","id":3.5}]`,
		"Jane\n4111111111111111\n321\n11/2029\n", "x\x1cy", "6011000990139424", "2720990000000000",
		"\u3000Mary\u00a0Ann  Lee\u2028", "١٢/٢٠٣٠",
	}
	const script = `
import json, sys
sys.path.insert(0, sys.argv[1])
from backend import catalog as c
def safe(f, *a):
    try:
        r = f(*a)
        return list(r) if isinstance(r, tuple) else r
    except ValueError as e:
        return {"error": str(e)}
out = []
for s in json.load(sys.stdin):
    out.append({
        "brand": c.detect_card_brand(s),
        "split": list(c.split_cardholder_name(s)),
        "expiry": safe(c.parse_expiry, s),
        "line": safe(c.parse_card_line, s),
        "sources": safe(lambda t: [list(x) for x in c.iter_card_sources(t)], s),
        "region": c.region_search_query(s),
        "country": c.country_defaults(s),
        "proxies": c.parse_proxy_presets(s),
    })
out.append(c.catalog_payload())
print(json.dumps(out, ensure_ascii=False))
`
	cmd := exec.Command(py, "-c", script, repo)
	in, _ := json.Marshal(inputs)
	cmd.Stdin = strings.NewReader(string(in))
	pyOut, err := cmd.Output()
	if err != nil {
		t.Fatalf("python: %v", err)
	}
	errv := func(err error) any { return map[string]any{"error": err.Error()} }
	var goRes []any
	for _, s := range inputs {
		f, l := SplitCardholderName(s)
		var expiry, line, sources any
		if m, y, err := ParseExpiry(s); err != nil {
			expiry = errv(err)
		} else {
			expiry = []string{m, y}
		}
		if c, err := ParseCardLine(s); err != nil {
			line = errv(err)
		} else {
			line = c
		}
		if src, err := IterCardSources(s); err != nil {
			sources = errv(err)
		} else {
			list := []any{}
			for _, x := range src {
				list = append(list, []any{x.LineNo, x.Raw})
			}
			sources = list
		}
		goRes = append(goRes, map[string]any{
			"brand": DetectCardBrand(s), "split": []string{f, l}, "expiry": expiry, "line": line,
			"sources": sources, "region": RegionSearchQuery(s), "country": CountryDefaults(s),
			"proxies": ParseProxyPresets(s),
		})
	}
	goRes = append(goRes, CatalogPayload())
	goJSON, _ := json.Marshal(goRes)
	var a, b any
	_ = json.Unmarshal(goJSON, &a)
	if err := json.Unmarshal(pyOut, &b); err != nil {
		t.Fatal(err)
	}
	al, bl := a.([]any), b.([]any)
	for i := range al {
		if !reflect.DeepEqual(al[i], bl[i]) {
			label := "catalog_payload"
			if i < len(inputs) {
				label = inputs[i]
			}
			t.Errorf("mismatch for %q:\n go: %v\n py: %v", label, al[i], bl[i])
		}
	}
}
