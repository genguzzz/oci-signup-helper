package cards

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/genguzzz/oci-signup-helper/internal/store"
)

const (
	good = "correct-vault-pass"
	bad  = "wrong-vault-passwd"
)

func card() map[string]any {
	return map[string]any{"cardholder_name": "Jane Doe", "number": "4111111111111111", "cvv": "321", "expiry": "11/2029"}
}

func openVault(t *testing.T, dir string) *CardVault {
	t.Helper()
	st, err := store.Open(dir, good)
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewCardVault(st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.Close() })
	return v
}

func mustAdd(t *testing.T, v *CardVault, data map[string]any) map[string]any {
	t.Helper()
	pub, err := v.AddCard(data)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// test_cards_only_vault_is_verified_against_card_payloads
func TestCardsOnlyVaultIsVerifiedAgainstCardPayloads(t *testing.T) {
	dir := t.TempDir()
	v := openVault(t, dir)
	mustAdd(t, v, card())
	v.Close()
	os.Remove(filepath.Join(dir, "vault.check"))
	_, err := store.Open(dir, bad)
	var vk *store.VaultKeyError
	if !errors.As(err, &vk) {
		t.Fatalf("expected VaultKeyError, got %v", err)
	}
}

// test_undecryptable_card_row_fails_vault_load
func TestUndecryptableCardRowFailsVaultLoad(t *testing.T) {
	dir := t.TempDir()
	v := openVault(t, dir)
	id := mustAdd(t, v, card())["id"].(string)
	v.Close()
	db, err := sql.Open("sqlite", filepath.Join(dir, "cards.db"))
	if err != nil {
		t.Fatal(err)
	}
	blob := append([]byte("C1"), make([]byte, 40)...)
	if _, err := db.Exec("UPDATE cards SET payload = ? WHERE id = ?", blob, id); err != nil {
		t.Fatal(err)
	}
	db.Close()
	st, _ := store.Open(dir, good)
	_, err = NewCardVault(st)
	var cv *CardVaultError
	if !errors.As(err, &cv) || cv.Msg != "card "+id+" cannot be decrypted; the vault is corrupt" {
		t.Fatalf("expected CardVaultError, got %v", err)
	}
}

// test_card_index_keeps_no_pan_or_cvv_and_decrypts_on_demand
func TestCardIndexKeepsNoPANOrCVV(t *testing.T) {
	dir := t.TempDir()
	v := openVault(t, dir)
	id := mustAdd(t, v, card())["id"].(string)
	v2 := openVault(t, dir)
	for _, vv := range []*CardVault{v, v2} {
		entry, _ := vv.cards.Get(id)
		if _, ok := entry["number"]; ok {
			t.Fatal("number in index")
		}
		if _, ok := entry["cvv"]; ok {
			t.Fatal("cvv in index")
		}
	}
	sec, err := v.GetSecret(id)
	if err != nil || sec == nil || sec["number"] != "4111111111111111" || sec["cvv"] != "321" {
		t.Fatalf("secret %v %v", sec != nil, err)
	}
	pub := v.GetPublic(id)
	if pub == nil || pub["last4"] != "1111" || pub["luhn_valid"] != true {
		t.Fatal(pub)
	}
	for _, k := range []string{"number", "cvv", "fingerprint"} {
		if _, ok := pub[k]; ok {
			t.Fatalf("public view has %s", k)
		}
	}
	if b, _ := json.Marshal(v.ListCards()); strings.Contains(string(b), "4111111111111111") || strings.Contains(string(b), "321\"") {
		t.Fatal("list leaks secrets")
	}
	if leaked, err := v.PlaintextLeaked(); err != nil || leaked {
		t.Fatalf("plaintext leaked: %v %v", leaked, err)
	}
	if v.GetPublic("missing") != nil {
		t.Fatal("missing card")
	}
	if s, err := v.GetSecret("missing"); s != nil || err != nil {
		t.Fatal("missing secret")
	}
}

// test_card_edit_without_number_keeps_stored_secret
func TestCardEditWithoutNumberKeepsStoredSecret(t *testing.T) {
	v := openVault(t, t.TempDir())
	id := mustAdd(t, v, card())["id"].(string)
	if _, err := v.UpdateCard(id, map[string]any{"notes": "renamed"}); err != nil {
		t.Fatal(err)
	}
	sec, _ := v.GetSecret(id)
	if sec["number"] != "4111111111111111" || sec["cvv"] != "321" || sec["notes"] != "renamed" {
		t.Fatal("secret changed")
	}
	var nf *CardNotFoundError
	if _, err := v.UpdateCard("nope", map[string]any{}); !errors.As(err, &nf) || nf.Msg != "card not found: nope" {
		t.Fatal(err)
	}
}

// test_card_import_still_skips_duplicates
func TestCardImportStillSkipsDuplicates(t *testing.T) {
	v := openVault(t, t.TempDir())
	mustAdd(t, v, card())
	res := v.ImportText("Jane Doe,4111111111111111,321,11/2029\nJohn Roe,5555555555554444,123,01/2030")
	if res["imported_count"] != 1 || res["skipped_count"] != 1 || res["error_count"] != 0 {
		t.Fatal(res)
	}
	res = v.ImportText("A\nB")
	if res["error_count"] != 1 || !reflect.DeepEqual(res["errors"], []string{"line 1: incomplete card block"}) {
		t.Fatal(res)
	}
	res = v.ImportText("Ann Lee\n6011111111111117\n999\n02/2031\nBad,4111,1,1/2030\nX,4012888888881881,12,1/2030")
	if res["imported_count"] != 1 || res["error_count"] != 2 {
		t.Fatal(res)
	}
	errs := res["errors"].([]string)
	if errs[0] != "line 5: card number must be 13-19 digits" || errs[1] != "line 6: security code (CVV) must be 3-4 digits" {
		t.Fatal(errs)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "6011111111111117") {
		t.Fatal("import result leaks PAN")
	}
	if len(v.ListCards()) != 3 {
		t.Fatal("count")
	}
}

// test_mark_used_does_not_touch_payload
func TestMarkUsedDoesNotTouchPayload(t *testing.T) {
	v := openVault(t, t.TempDir())
	id := mustAdd(t, v, card())["id"].(string)
	var blob, blob2 []byte
	var used int
	v.db.QueryRow("SELECT payload FROM cards WHERE id = ?", id).Scan(&blob)
	if err := v.MarkUsed(id); err != nil {
		t.Fatal(err)
	}
	v.db.QueryRow("SELECT payload, used_count FROM cards WHERE id = ?", id).Scan(&blob2, &used)
	if string(blob) != string(blob2) || used != 1 {
		t.Fatal("payload changed or count wrong")
	}
	if v.GetPublic(id)["used_count"] != 1 {
		t.Fatal("index count")
	}
}

func TestValidationMessages(t *testing.T) {
	v := openVault(t, t.TempDir())
	cases := []struct {
		data map[string]any
		msg  string
		typ  bool // CardVaultError (else plain ValueError)
	}{
		{nil, "card payload must be a JSON object", true},
		{map[string]any{}, "card number is required", true},
		{map[string]any{"number": "4111"}, "card number must be 13-19 digits", true},
		{map[string]any{"number": "4111111111111111"}, "security code (CVV) is required", true},
		{map[string]any{"number": "4111111111111111", "cvv": "1"}, "security code (CVV) must be 3-4 digits", true},
		{map[string]any{"number": "4111111111111111", "cvv": "123"}, "expiry month and year are required", true},
		{map[string]any{"number": "4111111111111111", "cvv": "123", "expiry": "13/2029"}, "expiry must be MM/YYYY (e.g. 10/2029)", false},
		{map[string]any{"number": "4111111111111111", "cvv": "123", "exp_month": 1.0, "exp_year": 2030.0, "brand": "JCB"}, "unsupported card brand: jcb", true},
		{map[string]any{"number": "4111111111111111", "cvv": "123", "expiry": "1/30"}, "cardholder name is required", true},
	}
	for _, c := range cases {
		_, err := v.AddCard(c.data)
		var cv *CardVaultError
		if err == nil || err.Error() != c.msg || errors.As(err, &cv) != c.typ {
			t.Errorf("%v: got %v", c.data, err)
		}
	}
	pub := mustAdd(t, v, map[string]any{"number": "5555-5555-5555-4444", "cvv": "123", "exp_month": "7", "exp_year": "2031", "brand": "MC", "cardholder_first": "Ann"})
	if pub["brand"] != "mastercard" || pub["label"] != "Mastercard •••• 4444" || pub["cardholder_name"] != "Ann" ||
		pub["exp_month"] != "07" || pub["masked"] != "•••• •••• •••• 4444" || pub["brand_label"] != "Mastercard" {
		t.Fatal(pub)
	}
	ok, err := v.DeleteCard(pub["id"].(string))
	if !ok || err != nil {
		t.Fatal(err)
	}
	var nf *CardNotFoundError
	if _, err := v.DeleteCard(pub["id"].(string)); !errors.As(err, &nf) {
		t.Fatal(err)
	}
}

func TestImportFileAndPurge(t *testing.T) {
	dir := t.TempDir()
	v := openVault(t, dir)
	if _, err := v.ImportFile(filepath.Join(dir, "missing.txt")); err == nil || err.Error() != "import file does not exist" {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "cards.txt")
	os.WriteFile(p, []byte("Jane Doe\t4111111111111111\t321\t11/2029\r\n"), 0o600)
	res, err := v.ImportFile(p)
	if err != nil || res["imported_count"] != 1 {
		t.Fatal(res, err)
	}
	if err := v.PurgeAll(); err != nil || len(v.ListCards()) != 0 {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(dir, "cards.db"))
	if st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
}

// ---------------------------------------------------------------- Python interop

func TestLegacyCardsEncMigration(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir, good)
	if err != nil {
		t.Fatal(err)
	}
	legacy := map[string]any{"cards": []any{map[string]any{
		"id": "abcdef123456", "label": "Old", "brand": "visa", "cardholder_name": "Old Timer",
		"cardholder_first": "Old", "cardholder_last": "Timer", "number": "4012888888881881", "cvv": "777",
		"exp_month": "05", "exp_year": "2032", "notes": "", "used_count": 2.0, "last_used_at": nil,
		"created_at": "2025-01-01T00:00:00Z", "updated_at": "2025-01-01T00:00:00Z",
	}}}
	if err := st.SaveNamed(StoreName, legacy); err != nil {
		t.Fatal(err)
	}
	v, err := NewCardVault(st)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if st.HasNamed(StoreName) {
		t.Fatal("cards.enc not purged")
	}
	pub := v.GetPublic("abcdef123456")
	if pub == nil || pub["used_count"] != 2 || pub["last4"] != "1881" {
		t.Fatal(pub)
	}
	sec, _ := v.GetSecret("abcdef123456")
	if sec["cvv"] != "777" {
		t.Fatal("cvv")
	}
}

func TestLegacyMigrationIsAtomicAndFillsMissingColumns(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir, good)
	if err != nil {
		t.Fatal(err)
	}
	legacy := map[string]any{"cards": []any{
		// No brand, expiry or timestamps: migrated with load()'s defaults instead of NULL.
		map[string]any{"id": "aaaaaa000001", "number": "4012888888881881", "cvv": "111"},
		map[string]any{"id": "bbbbbb000002", "number": "5555555555554444", "cvv": "222", "brand": "mastercard",
			"exp_month": "01", "exp_year": "2031", "created_at": "2025-01-01T00:00:00Z", "updated_at": "2025-01-01T00:00:00Z"},
	}}
	if err := st.SaveNamed(StoreName, legacy); err != nil {
		t.Fatal(err)
	}

	// Make the second insert fail: nothing may be committed and cards.enc must survive.
	db, err := sql.Open("sqlite", filepath.Join(dir, "cards.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE cards (id TEXT PRIMARY KEY, brand TEXT NOT NULL, last4 TEXT NOT NULL,
			exp_month TEXT NOT NULL, exp_year TEXT NOT NULL, payload BLOB NOT NULL,
			used_count INTEGER NOT NULL DEFAULT 0, last_used_at TEXT,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`CREATE TRIGGER fail_second BEFORE INSERT ON cards WHEN NEW.id = 'bbbbbb000002'
			BEGIN SELECT RAISE(ABORT, 'injected failure'); END`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewCardVault(st); err == nil {
		t.Fatal("expected the injected failure")
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM cards").Scan(&n); err != nil || n != 0 {
		t.Fatal("partial migration committed:", n, err)
	}
	if !st.HasNamed(StoreName) {
		t.Fatal("cards.enc purged after a failed migration")
	}

	// Once the failure is gone the retry migrates everything and purges cards.enc.
	if _, err := db.Exec("DROP TRIGGER fail_second"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	v, err := NewCardVault(st)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if st.HasNamed(StoreName) {
		t.Fatal("cards.enc not purged")
	}
	a, b := v.GetPublic("aaaaaa000001"), v.GetPublic("bbbbbb000002")
	if a == nil || b == nil || a["brand"] != "visa" || a["exp_month"] != "" || a["created_at"] == "" || b["last4"] != "4444" {
		t.Fatal(a, b)
	}
}
