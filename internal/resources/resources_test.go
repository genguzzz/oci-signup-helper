package resources

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/genguzzz/oci-signup-helper/internal/cards"
	"github.com/genguzzz/oci-signup-helper/internal/store"
)

const secret = "test-vault-secret-1234"

func makeStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	st, err := store.Open(dir, secret)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func newVault(t *testing.T, st *store.Store) *ResourceVault {
	t.Helper()
	v, err := NewResourceVault(st, false)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func mustT(t *testing.T) func(map[string]any, error) map[string]any {
	return func(m map[string]any, err error) map[string]any {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
}

// test_address_phone_email_crud_and_persistence
func TestAddressPhoneEmailCRUDAndPersistence(t *testing.T) {
	must := mustT(t)
	st := makeStore(t, filepath.Join(t.TempDir(), "vault"))
	v := newVault(t, st)

	addr := must(v.AddAddress(map[string]any{
		"label":          "Montana Billing",
		"country":        "United States",
		"address_line1":  "303 N Broadway",
		"city":           "Billings",
		"state_province": "Montana",
		"postal_code":    "59101",
		"county":         "Yellowstone County",
	}))
	if !strings.HasPrefix(addr["id"].(string), "addr-") || addr["locale"] != "en-US" || addr["timezone_id"] != "" {
		t.Fatal(addr)
	}
	phone := must(v.AddPhone(map[string]any{"label": "US Primary", "number": "+1 (406) 208-0550"}))
	if phone["number"] != "14062080550" || phone["country_code"] != "1" {
		t.Fatal(phone)
	}
	email := must(v.AddEmail(map[string]any{"label": "Main Gmail", "address": "Alice.Test@Gmail.com"}))
	if email["address"] != "alice.test@gmail.com" || email["provider"] != "gmail" {
		t.Fatal(email)
	}

	v2 := newVault(t, st)
	if len(v2.ListAddresses()) != 1 || len(v2.ListPhones()) != 1 || len(v2.ListEmails()) != 1 {
		t.Fatal("persistence")
	}
	upd := must(v2.UpdateAddress(addr["id"].(string), map[string]any{"city": "Bozeman"}))
	if upd["city"] != "Bozeman" || upd["label"] != "Montana Billing" {
		t.Fatal(upd)
	}
	if p := must(v2.FindOrCreatePhone("14062080550", "")); p["id"] != phone["id"] {
		t.Fatal("phone dedupe")
	}
	if e := must(v2.FindOrCreateEmail("ALICE.TEST@gmail.com", "")); e["id"] != email["id"] {
		t.Fatal("email dedupe")
	}
	if a := must(v2.FindOrCreateAddress(map[string]any{"address_line1": "303 n broadway", "city": "BOZEMAN", "postal_code": "59101"})); a["id"] != addr["id"] {
		t.Fatal("address dedupe")
	}

	if err := v2.DeleteAddress(addr["id"].(string)); err != nil {
		t.Fatal(err)
	}
	v2.DeletePhone(phone["id"].(string))
	v2.DeleteEmail(email["id"].(string))
	if len(v2.ListAddresses()) != 0 {
		t.Fatal("not deleted")
	}
	var nf *ResourceNotFoundError
	if err := v2.DeleteEmail(email["id"].(string)); !errors.As(err, &nf) || nf.Msg != "email not found: "+email["id"].(string) {
		t.Fatal(err)
	}
}

// test_preset_hydrates_from_resources_and_validates_card
func TestPresetHydratesFromResourcesAndValidatesCard(t *testing.T) {
	must := mustT(t)
	st := makeStore(t, filepath.Join(t.TempDir(), "vault"))
	cv, err := cards.NewCardVault(st)
	if err != nil {
		t.Fatal(err)
	}
	defer cv.Close()
	v := newVault(t, st)
	card, err := cv.AddCard(map[string]any{"cardholder_name": "Alice Walker", "number": "4111111111111111", "cvv": "123", "expiry": "10/2029"})
	if err != nil {
		t.Fatal(err)
	}
	addr := must(v.AddAddress(map[string]any{"country": "United States", "address_line1": "100 Market St", "city": "San Jose", "state_province": "California", "postal_code": "95113"}))
	phone := must(v.AddPhone(map[string]any{"number": "14085550199"}))
	email := must(v.AddEmail(map[string]any{"address": "alice@example.com"}))
	exists := func(id string) bool { return cv.GetPublic(id) != nil }

	preset := must(v.AddPreset(map[string]any{
		"name":       "US West Preset A",
		"address_id": addr["id"],
		"phone_id":   phone["id"],
		"email_id":   email["id"],
		"card_id":    card["id"],
		"proxy_url":  "socks5://127.0.0.1:10808",
		"profile": map[string]any{
			"first_name":   "Alice",
			"last_name":    "Walker",
			"account_name": "alice-west-01",
			"home_region":  "US West (San Jose)",
			"password":     "Str0ng!Password#2026",
		},
	}, exists, ""))
	prof := preset["profile"].(map[string]any)
	if prof["address_line1"] != "100 Market St" || prof["email"] != "alice@example.com" || prof["phone"] != "14085550199" || preset["card_id"] != card["id"] {
		t.Fatal(preset)
	}
	// No country-default timezone: empty means "align to the proxy exit IP".
	if prof["timezone_id"] != "" || prof["locale"] != "en-US" {
		t.Fatal(prof["timezone_id"], prof["locale"])
	}

	cloned := must(v.ClonePreset(preset["id"].(string)))
	if cloned["id"] == preset["id"] || !strings.Contains(cloned["name"].(string), "(Copy)") {
		t.Fatal(cloned)
	}

	_, err = v.AddPreset(map[string]any{"name": "Bad Card Preset", "card_id": "nonexistent", "profile": prof}, exists, "")
	var re *ResourceError
	if !errors.As(err, &re) || re.Msg != "payment card does not exist: nonexistent" {
		t.Fatal(err)
	}
	_, err = v.AddPreset(map[string]any{"profile": map[string]any{}}, nil, "")
	if !errors.As(err, &re) || re.Msg != "preset missing required fields: first_name, last_name, email, account_name, address_line1, city, postal_code, phone" {
		t.Fatal(err)
	}
	upd := must(v.UpdatePreset(preset["id"].(string), map[string]any{"options": map[string]any{"auto_start_trial": false}, "proxy_url": ""}, exists, ""))
	opts := upd["options"].(map[string]any)
	if opts["auto_start_trial"] != false || opts["auto_solve_captcha"] != true || upd["proxy_url"] != "" || upd["name"] != "US West Preset A" {
		t.Fatal(upd)
	}
	if _, err := v.UpdatePreset(preset["id"].(string), map[string]any{"proxy_url": "http://8.8.8.8:80"}, exists, ""); err == nil {
		t.Fatal("non-loopback proxy accepted")
	}
	if err := v.DeletePreset(cloned["id"].(string)); err != nil || len(v.ListPresets()) != 1 {
		t.Fatal(err)
	}
}

func TestValidationErrors(t *testing.T) {
	must := mustT(t)
	v := newVault(t, makeStore(t, t.TempDir()))
	cases := []struct {
		f   func() error
		msg string
	}{
		{func() error { _, e := v.AddAddress(nil); return e }, "address payload must be a JSON object"},
		{func() error { _, e := v.AddAddress(map[string]any{}); return e }, "address_line1 is required"},
		{func() error { _, e := v.AddAddress(map[string]any{"address_line1": "x"}); return e }, "city is required"},
		{func() error { _, e := v.AddAddress(map[string]any{"address_line1": "x", "city": "y"}); return e }, "postal_code is required"},
		{func() error { _, e := v.AddPhone(map[string]any{"number": "123"}); return e }, "phone number must contain 7-16 digits including country code"},
		{func() error { _, e := v.AddPhone(map[string]any{"number": "1234567", "status": "Gone"}); return e }, "invalid phone status: gone"},
		{func() error { _, e := v.AddEmail(map[string]any{"address": "nope"}); return e }, "valid email address is required"},
		{func() error { _, e := v.AddEmail(map[string]any{"address": "a@b.co", "provider": "yahoo"}); return e }, "invalid email provider: yahoo"},
		{func() error { _, e := v.AddEmail(map[string]any{"address": "a@b.co", "status": "x"}); return e }, "invalid email status: x"},
		{func() error { _, e := v.UpdatePhone("phn-0", map[string]any{}); return e }, "phone not found: phn-0"},
		{func() error { _, e := v.RecordEmailCheck("eml-0", ""); return e }, "email not found: eml-0"},
		{func() error { _, e := v.ClonePreset("prs-0"); return e }, "preset not found: prs-0"},
	}
	for _, c := range cases {
		if err := c.f(); err == nil || err.Error() != c.msg {
			t.Errorf("want %q got %v", c.msg, err)
		}
	}
	e := must(v.AddEmail(map[string]any{"address": "x@nodeseek.org"}))
	if e["provider"] != "nodeseek" || e["last_checked_at"] != nil || e["last_check_notice"] != "" {
		t.Fatal(e)
	}
	r := must(v.RecordEmailCheck(e["id"].(string), strings.Repeat("é", 300)))
	if len([]rune(r["last_check_notice"].(string))) != 240 || r["last_checked_at"] == nil {
		t.Fatal(r)
	}
	p := must(v.AddPhone(map[string]any{"number": "+44 20 7946 0958"}))
	if p["country_code"] != "44" || p["label"] != "+442079460958" || p["status"] != "active" {
		t.Fatal(p)
	}
	if !EmailRE.MatchString("a@b.c\n") || EmailRE.MatchString("a b@c.d") || EmailRE.MatchString("a@b　.c") {
		t.Fatal("EmailRE semantics")
	}
	if CleanPhoneDigits(" +1 (406) ２08 ") != "1406２08" {
		t.Fatal("clean phone digits")
	}
}

// ---------------------------------------------------------------- Python interop

func python(t *testing.T) (string, string) {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	if exec.Command(py, "-c", "import cryptography").Run() != nil {
		t.Skip("python cryptography not available")
	}
	_, file, _, _ := runtime.Caller(0)
	repo := filepath.Join(filepath.Dir(file), "..", "..")
	// The Python implementation was removed from the tree; the interop checks only run
	// against a checkout that still has it.
	if _, err := os.Stat(filepath.Join(repo, "backend")); err != nil {
		t.Skip("python backend not in this checkout")
	}
	return py, repo
}

const pyPrelude = `
import json, sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from backend.store import EncryptedStateStore
from backend.resources import ResourceVault
vault = ResourceVault(EncryptedStateStore(Path(sys.argv[2]), sys.argv[3]))
def dump():
    return {"addresses": vault.list_addresses(), "phones": vault.list_phones(), "emails": vault.list_emails(), "presets": vault.list_presets()}
`

func runPy(t *testing.T, body, dir string) map[string]any {
	t.Helper()
	py, repo := python(t)
	out, err := exec.Command(py, "-c", pyPrelude+body, repo, dir, secret).CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v %s", err, out)
	}
	var res map[string]any
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return res
}

func norm(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	json.Unmarshal(b, &out)
	return out
}

func dump(v *ResourceVault) map[string]any {
	return map[string]any{"addresses": v.ListAddresses(), "phones": v.ListPhones(), "emails": v.ListEmails(), "presets": v.ListPresets()}
}

// stripVolatile removes ids, timestamps and generated passwords for shape comparison.
func stripVolatile(x any) any {
	switch t := x.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, v := range t {
			switch k {
			case "id", "created_at", "updated_at", "last_checked_at", "address_id", "email_id", "phone_id", "password":
				out[k] = "*"
			default:
				out[k] = stripVolatile(v)
			}
		}
		return out
	case []any:
		out := []any{}
		for _, v := range t {
			out = append(out, stripVolatile(v))
		}
		return out
	}
	return x
}

var interopInputs = `[
  {"kind": "address", "data": {"country": "Japan", "address_line1": "  1-1 Chiyoda ", "city": "Tokyo", "postal_code": "100-0001", "notes": null, "county": 5}},
  {"kind": "address", "data": {"address_line1": "200 S Market St", "city": "San Jose", "state_province": "California", "postal_code": "95113", "label": ""}},
  {"kind": "phone", "data": {"number": "+81 3-1234-5678", "status": "USED"}},
  {"kind": "phone", "data": {"number": "14085550101", "country_code": "+1", "notes": "x"}},
  {"kind": "email", "data": {"address": " Bob@Example.com ", "provider": "Custom"}},
  {"kind": "email", "data": {"address": "jane@gmail.com", "label": "J"}},
  {"kind": "preset", "data": {"profile": {"first_name": "Jane", "last_name": "Doe", "email": "JANE@example.com", "account_name": "jd", "address_line1": "1 A St", "city": "B", "postal_code": "9", "phone": "+1 555 000 1111", "country": "Canada"}, "auto_solve_captcha": 0, "options": "x", "description": null}},
  {"kind": "preset", "data": {"name": "N", "profile": {"first_name": "Jane", "last_name": "Doe", "email": "j@example.com", "account_name": "jd", "address_line1": "1 A St", "city": "B", "postal_code": "9", "phone": "15550001111", "password": "Passw0rd!x"}, "options": {"auto_email_verify": null, "auto_submit_payment": "yes"}, "proxy_url": "http://localhost:8080"}}
]`

const pyApply = `
inputs = json.loads(sys.argv[4])
for item in inputs:
    getattr(vault, "add_" + item["kind"])(item["data"])
print(json.dumps(dump(), ensure_ascii=False))
`

func applyGo(t *testing.T, v *ResourceVault) {
	var inputs []struct {
		Kind string
		Data map[string]any
	}
	if err := json.Unmarshal([]byte(interopInputs), &inputs); err != nil {
		t.Fatal(err)
	}
	for _, in := range inputs {
		var err error
		switch in.Kind {
		case "address":
			_, err = v.AddAddress(in.Data)
		case "phone":
			_, err = v.AddPhone(in.Data)
		case "email":
			_, err = v.AddEmail(in.Data)
		case "preset":
			_, err = v.AddPreset(in.Data, nil, "")
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestPythonParityAndInterop(t *testing.T) {
	py, repo := python(t)
	// 1. Same inputs through Python and Go produce the same record shapes.
	pyDir := t.TempDir()
	out, err := exec.Command(py, "-c", pyPrelude+pyApply, repo, pyDir, secret, interopInputs).CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v %s", err, out)
	}
	var pyRes map[string]any
	if err := json.Unmarshal(out, &pyRes); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	goDir := t.TempDir()
	gv := newVault(t, makeStore(t, goDir))
	applyGo(t, gv)
	if a, b := stripVolatile(norm(t, dump(gv))), stripVolatile(norm(t, pyRes)); !reflect.DeepEqual(a, b) {
		t.Fatalf("shape mismatch\n go: %v\n py: %v", a, b)
	}

	// 2. Go reads the vault Python wrote.
	gpv := newVault(t, makeStore(t, pyDir))
	if a := norm(t, dump(gpv)); !reflect.DeepEqual(a, norm(t, pyRes)) {
		t.Fatalf("go read of python vault\n go: %v\n py: %v", a, pyRes)
	}
	// Go edits it; Python reads the result.
	addrID := gpv.ListAddresses()[0]["id"].(string)
	if _, err := gpv.UpdateAddress(addrID, map[string]any{"city": "Osaka"}); err != nil {
		t.Fatal(err)
	}
	pr := gpv.ListPresets()[0]
	if _, err := gpv.UpdatePreset(pr["id"].(string), map[string]any{"address_id": addrID}, nil, ""); err != nil {
		t.Fatal(err)
	}
	want := norm(t, dump(gpv))
	if got := runPy(t, `print(json.dumps(dump(), ensure_ascii=False))`, pyDir); !reflect.DeepEqual(norm(t, got), want) {
		t.Fatalf("python read of go edits\n py: %v\n go: %v", got, want)
	}

	// 3. Python reads the vault Go wrote and can update it.
	got := runPy(t, `print(json.dumps(dump(), ensure_ascii=False))`, goDir)
	if !reflect.DeepEqual(norm(t, got), norm(t, dump(gv))) {
		t.Fatalf("python read of go vault\n py: %v\n go: %v", got, dump(gv))
	}
}

func TestExplicitTimezoneIsKept(t *testing.T) {
	must := mustT(t)
	v := newVault(t, makeStore(t, filepath.Join(t.TempDir(), "vault")))
	addr := must(v.AddAddress(map[string]any{"country": "United States", "address_line1": "1 Main St", "city": "Austin",
		"postal_code": "73301", "timezone_id": "America/Chicago"}))
	if addr["timezone_id"] != "America/Chicago" {
		t.Fatal(addr)
	}
	preset := must(v.AddPreset(map[string]any{
		"name":       "Explicit TZ",
		"address_id": addr["id"],
		"profile": map[string]any{
			"first_name": "Alice", "last_name": "Walker", "email": "alice@example.com",
			"account_name": "alice-tz-01", "phone": "14085550199", "password": "Str0ng!Password#2026",
		},
	}, nil, ""))
	if tz := preset["profile"].(map[string]any)["timezone_id"]; tz != "America/Chicago" {
		t.Fatal(tz)
	}
}
