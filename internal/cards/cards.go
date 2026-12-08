// Package cards is backend/cards.py: the payment card vault (Visa, Mastercard, Amex, Discover).
//
// At rest the vault is a SQLite database (cards.db, mode 0600) shared byte-for-byte with the
// Python service. The PAN, CVV, cardholder name, label, and notes live only inside an
// AES-256-GCM payload (store.Seal, AAD b"card:"+id). Index columns (brand, last4, expiry, usage
// counters) stay queryable so the panel can list and select a card without the full number.
//
// The in-memory index holds only display fields; the PAN and CVV are decrypted from the
// database on demand. Public views never include the PAN or CVV.
//
// Schema (cards-sqlite-v1): see backend/cards.py.
package cards

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"

	"github.com/genguzzz/oci-signup-helper/internal/catalog"
	"github.com/genguzzz/oci-signup-helper/internal/catalog/pyval"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
	"github.com/genguzzz/oci-signup-helper/internal/privacy"
	"github.com/genguzzz/oci-signup-helper/internal/store"
)

// FormatVersion is FORMAT_VERSION.
const FormatVersion = "cards-sqlite-v1"

// StoreName is CardVault.STORE_NAME (legacy cards.enc).
const StoreName = "cards"

var secretKeys = []string{
	"label",
	"cardholder_name",
	"cardholder_first",
	"cardholder_last",
	"number",
	"cvv",
	"notes",
}

// CardVaultError is a validation error on card vault operations (HTTP 400).
type CardVaultError struct{ Msg string }

func (e *CardVaultError) Error() string { return e.Msg }

// CardNotFoundError: requested card ID does not exist (HTTP 404).
type CardNotFoundError struct{ Msg string }

func (e *CardNotFoundError) Error() string { return e.Msg }

func vaultErr(msg string) error { return &CardVaultError{Msg: msg} }

func notFound(id string) error { return &CardNotFoundError{Msg: "card not found: " + id} }

func chmodDB(path string) {
	for _, c := range []string{path, path + "-wal", path + "-shm"} {
		if _, err := os.Stat(c); err == nil {
			_ = os.Chmod(c, 0o600)
		}
	}
}

// CardVault is the thread-safe payment card store backed by encrypted SQLite.
type CardVault struct {
	store          *store.Store
	mu             sync.Mutex
	cards          *pyval.OrderedMap
	fingerprintKey []byte
	dbPath         string
	db             *sql.DB
}

// NewCardVault is CardVault(store).
func NewCardVault(st *store.Store) (*CardVault, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	v := &CardVault{
		store:          st,
		cards:          pyval.NewOrderedMap(),
		fingerprintKey: key,
		dbPath:         filepath.Join(st.DataDir, "cards.db"),
	}
	db, err := sql.Open("sqlite", v.dbPath)
	if err != nil {
		return nil, err
	}
	// One connection, like the single sqlite3.Connection in Python.
	db.SetMaxOpenConns(1)
	v.db = db
	if err := v.initDB(); err != nil {
		db.Close()
		return nil, err
	}
	if err := v.load(); err != nil {
		db.Close()
		return nil, err
	}
	return v, nil
}

// Close closes the database.
func (v *CardVault) Close() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.db.Close()
}

func (v *CardVault) initDB() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS vault_meta (
                k TEXT PRIMARY KEY,
                v TEXT NOT NULL
            )`,
		`CREATE TABLE IF NOT EXISTS cards (
                id TEXT PRIMARY KEY,
                brand TEXT NOT NULL,
                last4 TEXT NOT NULL,
                exp_month TEXT NOT NULL,
                exp_year TEXT NOT NULL,
                payload BLOB NOT NULL,
                used_count INTEGER NOT NULL DEFAULT 0,
                last_used_at TEXT,
                created_at TEXT NOT NULL,
                updated_at TEXT NOT NULL
            )`,
	}
	for _, s := range stmts {
		if _, err := v.db.Exec(s); err != nil {
			return err
		}
	}
	if _, err := v.db.Exec("INSERT OR IGNORE INTO vault_meta(k, v) VALUES ('format', ?)", FormatVersion); err != nil {
		return err
	}
	if _, err := v.db.Exec("INSERT OR IGNORE INTO vault_meta(k, v) VALUES ('cipher', 'aes-256-gcm')"); err != nil {
		return err
	}
	if _, err := v.db.Exec("INSERT OR IGNORE INTO vault_meta(k, v) VALUES ('kdf', 'scrypt')"); err != nil {
		return err
	}
	chmodDB(v.dbPath)
	return nil
}

func aad(cardID string) []byte { return []byte("card:" + cardID) }

// sealPayload writes the JSON body in _SECRET_KEYS order, like json.dumps on the Python dict.
func (v *CardVault) sealPayload(card map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range secretKeys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, _ := store.MarshalCompact(k)
		vb, err := store.MarshalCompact(jsonval.Or(card[k], ""))
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return v.store.Seal(aad(jsonval.String(card["id"])), buf.Bytes())
}

func (v *CardVault) openPayload(cardID string, blob []byte) (map[string]any, error) {
	raw, err := v.store.OpenSealed(aad(cardID), blob)
	if err != nil {
		return nil, err
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	m, ok := data.(map[string]any)
	if !ok {
		return nil, errors.New("card payload is not an object")
	}
	return m, nil
}

func dbValue(x any) any {
	switch t := x.(type) {
	case nil, string, int, int64, float64, bool, []byte:
		return t
	default:
		return jsonval.String(t)
	}
}

// execer is the Exec method shared by *sql.DB and *sql.Tx.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func (v *CardVault) persistUnlocked(card map[string]any) error {
	return v.persistWith(v.db, card)
}

func (v *CardVault) persistWith(ex execer, card map[string]any) error {
	payload, err := v.sealPayload(card)
	if err != nil {
		return err
	}
	_, err = ex.Exec(`
            INSERT INTO cards (
                id, brand, last4, exp_month, exp_year, payload,
                used_count, last_used_at, created_at, updated_at
            ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(id) DO UPDATE SET
                brand=excluded.brand,
                last4=excluded.last4,
                exp_month=excluded.exp_month,
                exp_year=excluded.exp_year,
                payload=excluded.payload,
                used_count=excluded.used_count,
                last_used_at=excluded.last_used_at,
                created_at=excluded.created_at,
                updated_at=excluded.updated_at
            `,
		jsonval.String(card["id"]),
		dbValue(card["brand"]),
		pyval.Tail(jsonval.String(card["number"]), 4),
		dbValue(card["exp_month"]),
		dbValue(card["exp_year"]),
		payload,
		int64(intOrZero(card["used_count"])),
		dbValue(card["last_used_at"]),
		dbValue(card["created_at"]),
		dbValue(card["updated_at"]),
	)
	if err != nil {
		return err
	}
	chmodDB(v.dbPath)
	return nil
}

// colStr is str(value) for a SQLite column value.
func colStr(x any) any {
	if b, ok := x.([]byte); ok {
		return string(b)
	}
	return x
}

func (v *CardVault) load() error {
	rows, err := v.db.Query("SELECT id, brand, exp_month, exp_year, payload, used_count, last_used_at, created_at, updated_at FROM cards")
	if err != nil {
		return err
	}
	type row struct {
		id, brand, expMonth, expYear, usedCount, lastUsedAt, createdAt, updatedAt any
		payload                                                                   []byte
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.brand, &r.expMonth, &r.expYear, &r.payload, &r.usedCount, &r.lastUsedAt, &r.createdAt, &r.updatedAt); err != nil {
			rows.Close()
			return err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(all) == 0 {
		return v.migrateLegacy()
	}
	for _, r := range all {
		cardID := jsonval.String(colStr(r.id))
		secret, err := v.openPayload(cardID, r.payload)
		if err != nil {
			return vaultErr(fmt.Sprintf("card %s cannot be decrypted; the vault is corrupt", cardID))
		}
		full := map[string]any{
			"id":               cardID,
			"label":            jsonval.Or(secret["label"], ""),
			"brand":            jsonval.StringOr(colStr(r.brand), "visa"),
			"cardholder_name":  jsonval.Or(secret["cardholder_name"], ""),
			"cardholder_first": jsonval.Or(secret["cardholder_first"], ""),
			"cardholder_last":  jsonval.Or(secret["cardholder_last"], ""),
			"number":           pyval.Digits(jsonval.StringOr(secret["number"], "")),
			"exp_month":        jsonval.StringOr(colStr(r.expMonth), ""),
			"exp_year":         jsonval.StringOr(colStr(r.expYear), ""),
			"notes":            jsonval.Or(secret["notes"], ""),
			"used_count":       intOrZero(r.usedCount),
			"last_used_at":     colStr(r.lastUsedAt),
			"created_at":       jsonval.StringOr(colStr(r.createdAt), ""),
			"updated_at":       jsonval.StringOr(colStr(r.updatedAt), ""),
		}
		v.cards.Set(cardID, v.indexEntry(full))
	}
	return nil
}

// migrateLegacy is the one-time move from the old whole-file cards.enc blob into SQLite.
func (v *CardVault) migrateLegacy() error {
	raw, err := v.store.Load(StoreName)
	if err != nil {
		return err
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	list, ok := m["cards"].([]any)
	if !ok {
		return nil
	}
	// One transaction for the whole import: a failure part-way leaves the database empty and
	// cards.enc in place, so the next start retries instead of orphaning the remaining cards.
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	var migrated []map[string]any
	now := jsonval.NowISO()
	for _, it := range list {
		item, ok := it.(map[string]any)
		if !ok || !jsonval.Bool(item["id"]) || !jsonval.Bool(item["number"]) {
			continue
		}
		// Python raised KeyError on a legacy record without these keys, and NULL would violate
		// the NOT NULL columns; fill the same defaults load() uses when reading a row.
		fillMissing(item, "brand", "visa")
		fillMissing(item, "exp_month", "")
		fillMissing(item, "exp_year", "")
		fillMissing(item, "created_at", now)
		fillMissing(item, "updated_at", jsonval.StringOr(item["created_at"], now))
		if err := v.persistWith(tx, item); err != nil {
			_ = tx.Rollback()
			return err
		}
		migrated = append(migrated, item)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, item := range migrated {
		v.cards.Set(jsonval.String(item["id"]), v.indexEntry(item))
	}
	_, err = v.store.PurgeNamed(StoreName)
	return err
}

// fillMissing sets m[k] to def when it is absent or None.
func fillMissing(m map[string]any, k string, def any) {
	if m[k] == nil {
		m[k] = def
	}
}

// fingerprint is the process-local keyed hash used only to detect duplicate imports.
func (v *CardVault) fingerprint(number, expMonth, expYear string) string {
	raw := number + "|" + expMonth + "|" + expYear
	var ascii strings.Builder
	for _, r := range raw {
		if r < 128 {
			ascii.WriteRune(r)
		}
	}
	mac := hmac.New(sha256.New, v.fingerprintKey)
	mac.Write([]byte(ascii.String()))
	return hex.EncodeToString(mac.Sum(nil))
}

// luhnValid is privacy.luhn_valid on a Python str (also accepts non-ASCII Nd digits).
func luhnValid(digits string) bool {
	d := pyval.Digits(digits)
	n := pyval.Len(d)
	if n < 13 || n > 19 {
		return false
	}
	ascii := true
	for i := 0; i < len(d); i++ {
		if d[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return privacy.LuhnValid(d)
	}
	rs := []rune(d)
	total, alt := 0, false
	for i := len(rs) - 1; i >= 0; i-- {
		x := int(rs[i]) - 48
		if alt {
			x *= 2
			if x > 9 {
				x -= 9
			}
		}
		total += x
		alt = !alt
	}
	return ((total%10)+10)%10 == 0
}

// indexEntry drops the PAN and CVV, keeping what listing, selection, and dedupe need.
func (v *CardVault) indexEntry(card map[string]any) map[string]any {
	digits := jsonval.StringOr(card["number"], "")
	entry := make(map[string]any, len(card)+1)
	for k, val := range card {
		if k != "number" && k != "cvv" {
			entry[k] = val
		}
	}
	if pyval.Len(digits) >= 4 {
		entry["last4"] = pyval.Tail(digits, 4)
	} else {
		entry["last4"] = "????"
	}
	entry["luhn_valid"] = luhnValid(digits)
	entry["fingerprint"] = v.fingerprint(digits, jsonval.StringOr(card["exp_month"], ""), jsonval.StringOr(card["exp_year"], ""))
	return entry
}

func (v *CardVault) readSecretUnlocked(cardID string) (map[string]any, error) {
	var payload []byte
	err := v.db.QueryRow("SELECT payload FROM cards WHERE id = ?", cardID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound(cardID)
	} else if err != nil {
		return nil, err
	}
	secret, err := v.openPayload(cardID, payload)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"number": pyval.Digits(jsonval.StringOr(secret["number"], "")),
		"cvv":    pyval.Digits(jsonval.StringOr(secret["cvv"], "")),
	}, nil
}

// PublicView is the safe representation. Never includes the PAN or CVV.
func PublicView(card map[string]any) map[string]any {
	last4 := jsonval.StringOr(card["last4"], "????")
	brand := jsonval.StringOr(card["brand"], "visa")
	info, ok := catalog.CardBrands[brand]
	if !ok {
		info = catalog.CardBrands["visa"]
	}
	return map[string]any{
		"id":               card["id"],
		"label":            jsonval.Or(card["label"], info["label"]+" •••• "+last4),
		"brand":            brand,
		"brand_label":      info["label"],
		"cardholder_name":  jsonval.Or(card["cardholder_name"], ""),
		"cardholder_first": jsonval.Or(card["cardholder_first"], ""),
		"cardholder_last":  jsonval.Or(card["cardholder_last"], ""),
		"last4":            last4,
		"masked":           "•••• •••• •••• " + last4,
		"exp_month":        jsonval.Or(card["exp_month"], ""),
		"exp_year":         jsonval.Or(card["exp_year"], ""),
		"luhn_valid":       jsonval.Bool(card["luhn_valid"]),
		"notes":            jsonval.Or(card["notes"], ""),
		"used_count":       intOrZero(card["used_count"]),
		"last_used_at":     card["last_used_at"],
		"created_at":       jsonval.Or(card["created_at"], ""),
		"updated_at":       jsonval.Or(card["updated_at"], ""),
	}
}

// ListCards returns public views, newest first.
func (v *CardVault) ListCards() []map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.listUnlocked()
}

func (v *CardVault) listUnlocked() []map[string]any {
	ordered := v.cards.SortedBy("created_at", true)
	out := make([]map[string]any, 0, len(ordered))
	for _, c := range ordered {
		out = append(out, PublicView(c))
	}
	return out
}

// GetPublic returns the public view, or nil when the card does not exist.
func (v *CardVault) GetPublic(cardID string) map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	if c, ok := v.cards.Get(cardID); ok && len(c) > 0 {
		return PublicView(c)
	}
	return nil
}

// GetSecret is in-process only: the full card, decrypted on demand for typing into the
// payment iframe. Returns (nil, nil) when the card does not exist.
func (v *CardVault) GetSecret(cardID string) (map[string]any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	card, ok := v.cards.Get(cardID)
	if !ok || len(card) == 0 {
		return nil, nil
	}
	full := make(map[string]any, len(card))
	for k, val := range card {
		if k != "last4" && k != "luhn_valid" && k != "fingerprint" {
			full[k] = val
		}
	}
	sec, err := v.readSecretUnlocked(cardID)
	if err != nil {
		return nil, err
	}
	for k, val := range sec {
		full[k] = val
	}
	return full, nil
}

// MarkUsed increments the usage counter without touching the payload.
func (v *CardVault) MarkUsed(cardID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	card, ok := v.cards.Get(cardID)
	if !ok || len(card) == 0 {
		return nil
	}
	card["used_count"] = intOrZero(card["used_count"]) + 1
	card["last_used_at"] = jsonval.NowISO()
	_, err := v.db.Exec("UPDATE cards SET used_count = ?, last_used_at = ? WHERE id = ?",
		int64(card["used_count"].(int)), card["last_used_at"], cardID)
	return err
}

var brandAliases = map[string]string{
	"vis":              "visa",
	"visa":             "visa",
	"mc":               "mastercard",
	"master":           "mastercard",
	"mastercard":       "mastercard",
	"amex":             "amex",
	"american express": "amex",
	"discover":         "discover",
}

func (v *CardVault) normalizeFields(data map[string]any, existing map[string]any) (map[string]any, error) {
	if data == nil {
		return nil, vaultErr("card payload must be a JSON object")
	}
	hasExisting := len(existing) > 0

	var digits string
	if rawNum := jsonval.Strip(jsonval.StringOr(data["number"], "")); rawNum != "" {
		digits = pyval.Digits(rawNum)
		if n := pyval.Len(digits); n < 13 || n > 19 {
			return nil, vaultErr("card number must be 13-19 digits")
		}
	} else if hasExisting {
		digits = jsonval.String(existing["number"])
	} else {
		return nil, vaultErr("card number is required")
	}

	var cvv string
	if rawCVV := jsonval.Strip(jsonval.StringOr(data["cvv"], "")); rawCVV != "" {
		cvv = pyval.Digits(rawCVV)
		if n := pyval.Len(cvv); n < 3 || n > 4 {
			return nil, vaultErr("security code (CVV) must be 3-4 digits")
		}
	} else if hasExisting {
		cvv = jsonval.String(existing["cvv"])
	} else {
		return nil, vaultErr("security code (CVV) is required")
	}

	var expMonth, expYear string
	var err error
	if jsonval.Strip(jsonval.StringOr(data["expiry"], "")) != "" {
		expMonth, expYear, err = catalog.ParseExpiry(jsonval.String(data["expiry"]))
	} else {
		fallback := func(key string) string {
			if jsonval.Bool(data[key]) {
				return jsonval.Strip(jsonval.String(data[key]))
			}
			if hasExisting {
				return jsonval.Strip(jsonval.String(existing[key]))
			}
			return ""
		}
		mRaw, yRaw := fallback("exp_month"), fallback("exp_year")
		if mRaw == "" || yRaw == "" {
			return nil, vaultErr("expiry month and year are required")
		}
		expMonth, expYear, err = catalog.ParseExpiry(mRaw + "/" + yRaw)
	}
	if err != nil {
		return nil, err // plain ValueError in Python, not CardVaultError
	}

	brandRaw := strings.ToLower(jsonval.Strip(jsonval.StringOr(data["brand"], "")))
	var brand string
	if brandRaw == "" || brandRaw == "auto" {
		brand = catalog.DetectCardBrand(digits)
	} else {
		brand = brandAliases[brandRaw]
		if _, ok := catalog.CardBrands[brand]; !ok {
			return nil, vaultErr("unsupported card brand: " + brandRaw)
		}
	}

	first := jsonval.Strip(jsonval.StringOr(data["cardholder_first"], ""))
	last := jsonval.Strip(jsonval.StringOr(data["cardholder_last"], ""))
	full := jsonval.Strip(jsonval.StringOr(data["cardholder_name"], ""))
	if first == "" && last == "" {
		if full != "" {
			first, last = catalog.SplitCardholderName(full)
		} else if hasExisting {
			first = jsonval.StringOr(existing["cardholder_first"], "")
			last = jsonval.StringOr(existing["cardholder_last"], "")
			full = jsonval.StringOr(existing["cardholder_name"], "")
		} else {
			return nil, vaultErr("cardholder name is required")
		}
	}
	if full == "" {
		var ps []string
		for _, p := range []string{first, last} {
			if p != "" {
				ps = append(ps, p)
			}
		}
		full = strings.Join(ps, " ")
	}

	brandLabel := catalog.CardBrands[brand]["label"]
	label := jsonval.Strip(jsonval.StringOr(data["label"], ""))
	if label == "" {
		if hasExisting && jsonval.Bool(existing["label"]) {
			label = jsonval.String(existing["label"])
		} else {
			label = brandLabel + " •••• " + pyval.Tail(digits, 4)
		}
	}

	// str(data.get("notes") if "notes" in data else (existing.get("notes") if existing else "") or "")
	var notesV any
	if nv, ok := data["notes"]; ok {
		notesV = nv
	} else {
		var e any = ""
		if hasExisting {
			e = existing["notes"]
		}
		notesV = jsonval.Or(e, "")
	}
	notes := jsonval.Strip(jsonval.String(notesV))

	return map[string]any{
		"label":            jsonval.TruncRunes(label, 80),
		"brand":            brand,
		"cardholder_name":  jsonval.TruncRunes(full, 100),
		"cardholder_first": jsonval.TruncRunes(first, 60),
		"cardholder_last":  jsonval.TruncRunes(last, 60),
		"number":           digits,
		"cvv":              cvv,
		"exp_month":        expMonth,
		"exp_year":         expYear,
		"notes":            jsonval.TruncRunes(notes, 240),
	}, nil
}

func tokenHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// AddCard validates and stores a new card, returning its public view.
func (v *CardVault) AddCard(data map[string]any) (map[string]any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.addCardUnlocked(data)
}

func (v *CardVault) addCardUnlocked(data map[string]any) (map[string]any, error) {
	fields, err := v.normalizeFields(data, nil)
	if err != nil {
		return nil, err
	}
	now := jsonval.NowISO()
	card := map[string]any{"id": tokenHex(6)}
	for k, val := range fields {
		card[k] = val
	}
	card["used_count"] = 0
	card["last_used_at"] = nil
	card["created_at"] = now
	card["updated_at"] = now
	if err := v.persistUnlocked(card); err != nil {
		return nil, err
	}
	id := card["id"].(string)
	v.cards.Set(id, v.indexEntry(card))
	c, _ := v.cards.Get(id)
	return PublicView(c), nil
}

// UpdateCard edits a card; empty number/CVV keep the stored secret.
func (v *CardVault) UpdateCard(cardID string, data map[string]any) (map[string]any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	index, ok := v.cards.Get(cardID)
	if !ok || len(index) == 0 {
		return nil, notFound(cardID)
	}
	sec, err := v.readSecretUnlocked(cardID)
	if err != nil {
		return nil, err
	}
	existing := pyval.CopyMap(index)
	for k, val := range sec {
		existing[k] = val
	}
	fields, err := v.normalizeFields(data, existing)
	if err != nil {
		return nil, err
	}
	updated := pyval.CopyMap(existing)
	for k, val := range fields {
		updated[k] = val
	}
	updated["updated_at"] = jsonval.NowISO()
	delete(updated, "last4")
	delete(updated, "luhn_valid")
	delete(updated, "fingerprint")
	if err := v.persistUnlocked(updated); err != nil {
		return nil, err
	}
	v.cards.Set(cardID, v.indexEntry(updated))
	c, _ := v.cards.Get(cardID)
	return PublicView(c), nil
}

// DeleteCard removes a card. Returns true, or *CardNotFoundError.
func (v *CardVault) DeleteCard(cardID string) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, ok := v.cards.Get(cardID); !ok {
		return false, notFound(cardID)
	}
	v.cards.Delete(cardID)
	if _, err := v.db.Exec("DELETE FROM cards WHERE id = ?", cardID); err != nil {
		return false, err
	}
	chmodDB(v.dbPath)
	return true, nil
}

// ImportText imports lines of '姓名，卡号，安全码，MM/YYYY'. Results never echo secrets.
func (v *CardVault) ImportText(text string) map[string]any {
	imported := []map[string]any{}
	skipped := 0
	errs := []string{}

	sources, err := catalog.IterCardSources(text)
	if err != nil {
		return map[string]any{
			"imported_count": 0,
			"skipped_count":  0,
			"error_count":    1,
			"imported":       []map[string]any{},
			"errors":         []string{err.Error()},
		}
	}

	v.mu.Lock()
	existingFPs := map[string]bool{}
	for _, c := range v.cards.Values() {
		existingFPs[jsonval.StringOr(c["fingerprint"], "")] = true
	}
	for _, src := range sources {
		parsed, err := catalog.ParseCardLine(src.Raw)
		if err == nil {
			if len(parsed) == 0 {
				continue
			}
			fp := v.fingerprint(parsed["number"].(string), parsed["exp_month"].(string), parsed["exp_year"].(string))
			if existingFPs[fp] {
				skipped++
				continue
			}
			existingFPs[fp] = true
			var pub map[string]any
			if pub, err = v.addCardUnlocked(parsed); err == nil {
				imported = append(imported, pub)
			}
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("line %d: %s", src.LineNo, err.Error()))
		}
	}
	v.mu.Unlock()

	if len(errs) > 20 {
		errs = errs[:20]
	}
	return map[string]any{
		"imported_count": len(imported),
		"skipped_count":  skipped,
		"error_count":    len(errs),
		"imported":       imported,
		"errors":         errs,
	}
}

// ImportFile reads a UTF-8 text file (invalid bytes ignored) and imports it.
func (v *CardVault) ImportFile(path string) (map[string]any, error) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, vaultErr("import file does not exist")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	content := strings.ToValidUTF8(string(raw), "")
	return v.ImportText(content), nil
}

// PurgeAll deletes every card, vacuums the database and removes the legacy cards.enc.
func (v *CardVault) PurgeAll() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.cards.Clear()
	if _, err := v.db.Exec("DELETE FROM cards"); err != nil {
		return err
	}
	_, _ = v.db.Exec("VACUUM")
	if _, err := v.store.PurgeNamed(StoreName); err != nil {
		return err
	}
	chmodDB(v.dbPath)
	return nil
}

// PlaintextLeaked reports whether a Luhn-valid card number is sitting in the database file.
func (v *CardVault) PlaintextLeaked() (bool, error) {
	main, err := os.ReadFile(v.dbPath)
	if err != nil {
		return false, err
	}
	blobs := [][]byte{main}
	for _, suffix := range []string{"-wal", "-shm"} {
		if b, err := os.ReadFile(v.dbPath + suffix); err == nil {
			blobs = append(blobs, b)
		}
	}
	for _, b := range blobs {
		// latin1 decode keeps one code point per byte; only ASCII digits matter.
		if privacy.ContainsPaymentCardNumber(string(b)) {
			return true, nil
		}
	}
	return false, nil
}

// intOrZero reads a stored counter; a missing or malformed value counts as 0.
func intOrZero(v any) int {
	n, _ := jsonval.Int(v)
	return n
}
