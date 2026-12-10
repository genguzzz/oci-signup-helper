// Package resources is backend/resources.py: encrypted vaults for Addresses, Phones, Emails,
// and Two-Form Presets.
//
// All records are stored in resources.enc via store.Store (AES-256-GCM, mode 0600). Presets
// bundle every required field across both registration forms (identity + account/region +
// billing address/phone) together with a payment card ID, proxy URL, and automation flags.
//
// Records are map[string]any with exactly the keys the Python service stores. Records loaded
// from disk carry JSON-decoded values (numbers are float64); records created in this process
// use the same shapes (used_count is float64 0 so both kinds look alike).
package resources

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/genguzzz/oci-signup-helper/internal/catalog"
	"github.com/genguzzz/oci-signup-helper/internal/catalog/pyval"
	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
	"github.com/genguzzz/oci-signup-helper/internal/store"
)

// EmailRE is EMAIL_RE = ^[^@\s]+@[^@\s]+\.[^@\s]+$ with Python's Unicode \s and re.match
// semantics ($ also matches before one trailing newline).
var EmailRE = regexp.MustCompile(`^[^@` + pyval.SpaceClass + `]+@[^@` + pyval.SpaceClass + `]+\.[^@` + pyval.SpaceClass + `]+\n?$`)

// ValidContactStatuses is VALID_CONTACT_STATUSES.
var ValidContactStatuses = map[string]bool{"active": true, "used": true, "retired": true}

// ValidEmailProviders is VALID_EMAIL_PROVIDERS.
var ValidEmailProviders = map[string]bool{"mailhub": true, "gmail": true, "nodeseek": true, "custom": true}

// PresetProfileFields is PRESET_PROFILE_FIELDS.
var PresetProfileFields = []string{
	// Form 1 - Identity
	"country",
	"account_type",
	"first_name",
	"last_name",
	"alternate_name",
	"email",
	// Form 2 - Account & Region
	"password",
	"department_name",
	"job_title",
	"account_name",
	"home_region",
	// Form 2 - Billing Address & Phone
	"address_line1",
	"address_line2",
	"city",
	"state_province",
	"postal_code",
	"county",
	"phone",
	// Browser locale overrides
	"locale",
	"timezone_id",
}

// PresetRequiredProfileFields is PRESET_REQUIRED_PROFILE_FIELDS.
var PresetRequiredProfileFields = []string{
	"country",
	"first_name",
	"last_name",
	"email",
	"password",
	"account_name",
	"home_region",
	"address_line1",
	"city",
	"postal_code",
	"phone",
}

// StoreName is ResourceVault.STORE_NAME.
const StoreName = "resources"

// CleanPhoneDigits normalizes a phone to digits only (country code included, no leading '+').
func CleanPhoneDigits(raw string) string { return pyval.Digits(jsonval.Strip(raw)) }

// ResourceError is the HTTP 400 validation error for resource vault operations.
type ResourceError struct{ Msg string }

func (e *ResourceError) Error() string { return e.Msg }

// ResourceNotFoundError is the HTTP 404 not found error for resource vault operations.
type ResourceNotFoundError struct{ Msg string }

func (e *ResourceNotFoundError) Error() string { return e.Msg }

func resErr(format string, a ...any) error { return &ResourceError{Msg: fmt.Sprintf(format, a...)} }

func notFound(kind, id string) error {
	return &ResourceNotFoundError{Msg: kind + " not found: " + id}
}

// ResourceVault is the thread-safe encrypted store for addresses, phones, emails, and presets.
type ResourceVault struct {
	store         *store.Store
	allowNonLocal bool
	mu            sync.Mutex
	addresses     *pyval.OrderedMap
	phones        *pyval.OrderedMap
	emails        *pyval.OrderedMap
	presets       *pyval.OrderedMap
}

// NewResourceVault is ResourceVault(store, allow_non_local=...).
func NewResourceVault(st *store.Store, allowNonLocal bool) (*ResourceVault, error) {
	v := &ResourceVault{
		store:         st,
		allowNonLocal: allowNonLocal,
		addresses:     pyval.NewOrderedMap(),
		phones:        pyval.NewOrderedMap(),
		emails:        pyval.NewOrderedMap(),
		presets:       pyval.NewOrderedMap(),
	}
	if err := v.load(); err != nil {
		return nil, err
	}
	return v, nil
}

func (v *ResourceVault) load() error {
	raw, err := v.store.Load(StoreName)
	if err != nil {
		return err
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	for key, dst := range map[string]*pyval.OrderedMap{
		"addresses": v.addresses, "phones": v.phones, "emails": v.emails, "presets": v.presets,
	} {
		list, _ := m[key].([]any) // TODO(port): Python iterates any truthy iterable here
		for _, it := range list {
			if item, ok := it.(map[string]any); ok && jsonval.Bool(item["id"]) {
				dst.Set(jsonval.String(item["id"]), item)
			}
		}
	}
	return nil
}

func (v *ResourceVault) saveUnlocked() error {
	return v.store.SaveNamed(StoreName, map[string]any{
		"addresses": v.addresses.SortedBy("created_at", false),
		"phones":    v.phones.SortedBy("created_at", false),
		"emails":    v.emails.SortedBy("created_at", false),
		"presets":   v.presets.SortedBy("created_at", false),
	})
}

// PurgeAll clears every record and securely deletes resources.enc.
func (v *ResourceVault) PurgeAll() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.addresses.Clear()
	v.phones.Clear()
	v.emails.Clear()
	v.presets.Clear()
	_, err := v.store.PurgeNamed(StoreName)
	return err
}

func tokenHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// picker reproduces the nested pick() helper of the _normalize_* methods.
func picker(data, existing map[string]any) func(key, def string) string {
	return func(key, def string) string {
		if val, ok := data[key]; ok && val != nil {
			return jsonval.Strip(jsonval.String(val))
		}
		if existing != nil {
			return jsonval.Strip(jsonval.StringOr(existing[key], def))
		}
		return def
	}
}

func copyList(vals []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(vals))
	for _, x := range vals {
		out = append(out, pyval.CopyMap(x))
	}
	return out
}

func merge(parts ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, p := range parts {
		for k, x := range p {
			out[k] = x
		}
	}
	return out
}

// -------------------------------------------------------------- Addresses

func (v *ResourceVault) normalizeAddress(data, existing map[string]any) (map[string]any, error) {
	if data == nil {
		return nil, resErr("address payload must be a JSON object")
	}
	pick := picker(data, existing)

	country := pick("country", "United States")
	if country == "" {
		country = "United States"
	}
	addressLine1 := pick("address_line1", "")
	addressLine2 := pick("address_line2", "")
	city := pick("city", "")
	stateProvince := pick("state_province", "")
	postalCode := pick("postal_code", "")
	county := pick("county", "")
	cdef := catalog.CountryDefaults(country)
	locale := pick("locale", "")
	if locale == "" {
		locale = cdef["locale"]
	}
	// An empty timezone_id stays empty: the browser then aligns the timezone to the proxy exit
	// IP (see engine normalizeTask). Only an explicit value pins it.
	timezoneID := pick("timezone_id", "")
	notes := pick("notes", "")

	if addressLine1 == "" {
		return nil, resErr("address_line1 is required")
	}
	if city == "" {
		return nil, resErr("city is required")
	}
	if postalCode == "" {
		return nil, resErr("postal_code is required")
	}
	if err := catalog.CheckLocaleTimezone(locale, timezoneID); err != nil {
		return nil, resErr("%s", err)
	}

	label := pick("label", "")
	if label == "" {
		var parts []string
		for _, p := range []string{addressLine1, city, stateProvince} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		label = strings.Join(parts, ", ")
	}

	return map[string]any{
		"label":          jsonval.TruncRunes(label, 100),
		"country":        jsonval.TruncRunes(country, 80),
		"address_line1":  jsonval.TruncRunes(addressLine1, 160),
		"address_line2":  jsonval.TruncRunes(addressLine2, 160),
		"city":           jsonval.TruncRunes(city, 80),
		"state_province": jsonval.TruncRunes(stateProvince, 80),
		"postal_code":    jsonval.TruncRunes(postalCode, 32),
		"county":         jsonval.TruncRunes(county, 80),
		"locale":         jsonval.TruncRunes(locale, 32),
		"timezone_id":    jsonval.TruncRunes(timezoneID, 64),
		"notes":          jsonval.TruncRunes(notes, 240),
	}, nil
}

// ListAddresses returns copies, newest first.
func (v *ResourceVault) ListAddresses() []map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	return copyList(v.addresses.SortedBy("created_at", true))
}

func getCopy(m *pyval.OrderedMap, id string) map[string]any {
	if x, ok := m.Get(id); ok && len(x) > 0 {
		return pyval.CopyMap(x)
	}
	return nil
}

// GetAddress returns a copy, or nil.
func (v *ResourceVault) GetAddress(addressID string) map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	return getCopy(v.addresses, addressID)
}

// AddAddress validates and stores a new address.
func (v *ResourceVault) AddAddress(data map[string]any) (map[string]any, error) {
	fields, err := v.normalizeAddress(data, nil)
	if err != nil {
		return nil, err
	}
	now := jsonval.NowISO()
	entry := merge(map[string]any{"id": "addr-" + tokenHex(4)}, fields, map[string]any{"created_at": now, "updated_at": now})
	v.mu.Lock()
	defer v.mu.Unlock()
	v.addresses.Set(entry["id"].(string), entry)
	if err := v.saveUnlocked(); err != nil {
		return nil, err
	}
	return pyval.CopyMap(entry), nil
}

// UpdateAddress merges data into an existing address.
func (v *ResourceVault) UpdateAddress(addressID string, data map[string]any) (map[string]any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	existing, ok := v.addresses.Get(addressID)
	if !ok || len(existing) == 0 {
		return nil, notFound("address", addressID)
	}
	fields, err := v.normalizeAddress(data, existing)
	if err != nil {
		return nil, err
	}
	updated := merge(existing, fields, map[string]any{"updated_at": jsonval.NowISO()})
	v.addresses.Set(addressID, updated)
	if err := v.saveUnlocked(); err != nil {
		return nil, err
	}
	return pyval.CopyMap(updated), nil
}

// DeleteAddress removes an address.
func (v *ResourceVault) DeleteAddress(addressID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, ok := v.addresses.Get(addressID); !ok {
		return notFound("address", addressID)
	}
	v.addresses.Delete(addressID)
	return v.saveUnlocked()
}

// FindOrCreateAddress returns an existing address with the same line1/city/postal/country
// (case-insensitive) or adds a new one.
func (v *ResourceVault) FindOrCreateAddress(data map[string]any) (map[string]any, error) {
	fields, err := v.normalizeAddress(data, nil)
	if err != nil {
		return nil, err
	}
	eq := func(a any, b any) bool {
		return strings.ToLower(pyval.AsString(a)) == strings.ToLower(pyval.AsString(b))
	}
	v.mu.Lock()
	for _, existing := range v.addresses.Values() {
		if eq(existing["address_line1"], fields["address_line1"]) &&
			eq(existing["city"], fields["city"]) &&
			eq(existing["postal_code"], fields["postal_code"]) &&
			eq(existing["country"], fields["country"]) {
			out := pyval.CopyMap(existing)
			v.mu.Unlock()
			return out, nil
		}
	}
	v.mu.Unlock()
	return v.AddAddress(fields)
}

// ---------------------------------------------------------------- Phones

func (v *ResourceVault) normalizePhone(data, existing map[string]any) (map[string]any, error) {
	if data == nil {
		return nil, resErr("phone payload must be a JSON object")
	}
	pick := picker(data, existing)

	digits := CleanPhoneDigits(pick("number", ""))
	if n := pyval.Len(digits); n < 7 || n > 16 {
		return nil, resErr("phone number must contain 7-16 digits including country code")
	}

	cc := pyval.Digits(pick("country_code", ""))
	if cc == "" {
		if strings.HasPrefix(digits, "1") && pyval.Len(digits) == 11 {
			cc = "1"
		} else {
			cc = jsonval.TruncRunes(digits, 2)
		}
	}

	status := strings.ToLower(pick("status", "active"))
	if status == "" {
		status = "active"
	}
	if !ValidContactStatuses[status] {
		return nil, resErr("invalid phone status: %s", status)
	}

	label := pick("label", "")
	if label == "" {
		label = "+" + digits
	}
	notes := pick("notes", "")

	return map[string]any{
		"label":        jsonval.TruncRunes(label, 80),
		"country_code": jsonval.TruncRunes(cc, 4),
		"number":       digits,
		"status":       status,
		"notes":        jsonval.TruncRunes(notes, 240),
	}, nil
}

// ListPhones returns copies, newest first.
func (v *ResourceVault) ListPhones() []map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	return copyList(v.phones.SortedBy("created_at", true))
}

// GetPhone returns a copy, or nil.
func (v *ResourceVault) GetPhone(phoneID string) map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	return getCopy(v.phones, phoneID)
}

// AddPhone validates and stores a new phone.
func (v *ResourceVault) AddPhone(data map[string]any) (map[string]any, error) {
	fields, err := v.normalizePhone(data, nil)
	if err != nil {
		return nil, err
	}
	now := jsonval.NowISO()
	entry := merge(map[string]any{"id": "phn-" + tokenHex(4)}, fields, map[string]any{
		"used_count": float64(0),
		"created_at": now,
		"updated_at": now,
	})
	v.mu.Lock()
	defer v.mu.Unlock()
	v.phones.Set(entry["id"].(string), entry)
	if err := v.saveUnlocked(); err != nil {
		return nil, err
	}
	return pyval.CopyMap(entry), nil
}

// UpdatePhone merges data into an existing phone.
func (v *ResourceVault) UpdatePhone(phoneID string, data map[string]any) (map[string]any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	existing, ok := v.phones.Get(phoneID)
	if !ok || len(existing) == 0 {
		return nil, notFound("phone", phoneID)
	}
	fields, err := v.normalizePhone(data, existing)
	if err != nil {
		return nil, err
	}
	updated := merge(existing, fields, map[string]any{"updated_at": jsonval.NowISO()})
	v.phones.Set(phoneID, updated)
	if err := v.saveUnlocked(); err != nil {
		return nil, err
	}
	return pyval.CopyMap(updated), nil
}

// DeletePhone removes a phone.
func (v *ResourceVault) DeletePhone(phoneID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, ok := v.phones.Get(phoneID); !ok {
		return notFound("phone", phoneID)
	}
	v.phones.Delete(phoneID)
	return v.saveUnlocked()
}

// FindOrCreatePhone is find_or_create_phone(number, label=label).
func (v *ResourceVault) FindOrCreatePhone(number, label string) (map[string]any, error) {
	digits := CleanPhoneDigits(number)
	v.mu.Lock()
	for _, existing := range v.phones.Values() {
		if s, ok := existing["number"].(string); ok && s == digits {
			out := pyval.CopyMap(existing)
			v.mu.Unlock()
			return out, nil
		}
	}
	v.mu.Unlock()
	if label == "" {
		label = "+" + digits
	}
	return v.AddPhone(map[string]any{"number": digits, "label": label})
}

// ---------------------------------------------------------------- Emails

func (v *ResourceVault) normalizeEmail(data, existing map[string]any) (map[string]any, error) {
	if data == nil {
		return nil, resErr("email payload must be a JSON object")
	}
	pick := picker(data, existing)

	address := strings.ToLower(pick("address", ""))
	if address == "" || !EmailRE.MatchString(address) {
		return nil, resErr("valid email address is required")
	}

	provider := strings.ToLower(pick("provider", ""))
	if provider == "" {
		switch {
		case strings.HasSuffix(address, "@gmail.com"):
			provider = "gmail"
		case strings.HasSuffix(address, "@nodeseek.org"):
			provider = "nodeseek"
		default:
			provider = "mailhub"
		}
	}
	if !ValidEmailProviders[provider] {
		return nil, resErr("invalid email provider: %s", provider)
	}

	status := strings.ToLower(pick("status", "active"))
	if status == "" {
		status = "active"
	}
	if !ValidContactStatuses[status] {
		return nil, resErr("invalid email status: %s", status)
	}

	label := pick("label", "")
	if label == "" {
		label = address
	}
	notes := pick("notes", "")

	return map[string]any{
		"label":    jsonval.TruncRunes(label, 100),
		"address":  jsonval.TruncRunes(address, 160),
		"provider": provider,
		"status":   status,
		"notes":    jsonval.TruncRunes(notes, 240),
	}, nil
}

// ListEmails returns copies, newest first.
func (v *ResourceVault) ListEmails() []map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	return copyList(v.emails.SortedBy("created_at", true))
}

// GetEmail returns a copy, or nil.
func (v *ResourceVault) GetEmail(emailID string) map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	return getCopy(v.emails, emailID)
}

// AddEmail validates and stores a new email.
func (v *ResourceVault) AddEmail(data map[string]any) (map[string]any, error) {
	fields, err := v.normalizeEmail(data, nil)
	if err != nil {
		return nil, err
	}
	now := jsonval.NowISO()
	entry := merge(map[string]any{"id": "eml-" + tokenHex(4)}, fields, map[string]any{
		"used_count":        float64(0),
		"last_checked_at":   nil,
		"last_check_notice": "",
		"created_at":        now,
		"updated_at":        now,
	})
	v.mu.Lock()
	defer v.mu.Unlock()
	v.emails.Set(entry["id"].(string), entry)
	if err := v.saveUnlocked(); err != nil {
		return nil, err
	}
	return pyval.CopyMap(entry), nil
}

// UpdateEmail merges data into an existing email.
func (v *ResourceVault) UpdateEmail(emailID string, data map[string]any) (map[string]any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	existing, ok := v.emails.Get(emailID)
	if !ok || len(existing) == 0 {
		return nil, notFound("email", emailID)
	}
	fields, err := v.normalizeEmail(data, existing)
	if err != nil {
		return nil, err
	}
	updated := merge(existing, fields, map[string]any{"updated_at": jsonval.NowISO()})
	v.emails.Set(emailID, updated)
	if err := v.saveUnlocked(); err != nil {
		return nil, err
	}
	return pyval.CopyMap(updated), nil
}

// RecordEmailCheck stamps last_checked_at / last_check_notice (notice truncated to 240).
func (v *ResourceVault) RecordEmailCheck(emailID, notice string) (map[string]any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	existing, ok := v.emails.Get(emailID)
	if !ok || len(existing) == 0 {
		return nil, notFound("email", emailID)
	}
	existing["last_checked_at"] = jsonval.NowISO()
	existing["last_check_notice"] = jsonval.TruncRunes(notice, 240)
	existing["updated_at"] = jsonval.NowISO()
	if err := v.saveUnlocked(); err != nil {
		return nil, err
	}
	return pyval.CopyMap(existing), nil
}

// DeleteEmail removes an email.
func (v *ResourceVault) DeleteEmail(emailID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, ok := v.emails.Get(emailID); !ok {
		return notFound("email", emailID)
	}
	v.emails.Delete(emailID)
	return v.saveUnlocked()
}

// FindOrCreateEmail is find_or_create_email(address, label=label).
func (v *ResourceVault) FindOrCreateEmail(address, label string) (map[string]any, error) {
	cleaned := strings.ToLower(jsonval.Strip(address))
	v.mu.Lock()
	for _, existing := range v.emails.Values() {
		if strings.ToLower(pyval.AsString(existing["address"])) == cleaned {
			out := pyval.CopyMap(existing)
			v.mu.Unlock()
			return out, nil
		}
	}
	v.mu.Unlock()
	if label == "" {
		label = cleaned
	}
	return v.AddEmail(map[string]any{"address": cleaned, "label": label})
}

// --------------------------------------------------------------- Presets

// lookups lets normalizePreset read linked records with or without holding the lock
// (Python's RLock is re-entrant; Go's mutex is not).
type lookups struct {
	address, email, phone func(id string) map[string]any
}

func (v *ResourceVault) lockedLookups() lookups {
	return lookups{v.GetAddress, v.GetEmail, v.GetPhone}
}

func (v *ResourceVault) unlockedLookups() lookups {
	return lookups{
		func(id string) map[string]any { return getCopy(v.addresses, id) },
		func(id string) map[string]any { return getCopy(v.emails, id) },
		func(id string) map[string]any { return getCopy(v.phones, id) },
	}
}

// keyOrExisting is str(data.get(k) if k in data else (existing.get(k) if existing else "") or "").
func keyOrExisting(data, existing map[string]any, key string) string {
	if val, ok := data[key]; ok {
		return jsonval.String(val)
	}
	var e any = ""
	if len(existing) > 0 {
		e = existing[key]
	}
	return jsonval.StringOr(e, "")
}

func (v *ResourceVault) normalizePreset(data, existing map[string]any, cardExists func(string) bool, defaultProxy string, lk lookups) (map[string]any, error) {
	if data == nil {
		return nil, resErr("preset payload must be a JSON object")
	}

	srcProfile := data
	if p, ok := data["profile"].(map[string]any); ok {
		srcProfile = p
	}
	var prevProfile map[string]any
	if len(existing) > 0 {
		prevProfile = pyval.AsMap(existing["profile"])
	}

	// Optional linked resource IDs: hydrate missing fields from saved address/email/phone
	addressID := jsonval.Strip(keyOrExisting(data, existing, "address_id"))
	emailID := jsonval.Strip(keyOrExisting(data, existing, "email_id"))
	phoneID := jsonval.Strip(keyOrExisting(data, existing, "phone_id"))

	var linkedAddr, linkedEmail, linkedPhone map[string]any
	if addressID != "" {
		linkedAddr = lk.address(addressID)
	}
	if emailID != "" {
		linkedEmail = lk.email(emailID)
	}
	if phoneID != "" {
		linkedPhone = lk.phone(phoneID)
	}

	profile := map[string]string{}
	for _, key := range PresetProfileFields {
		var val string
		sv, inSrc := srcProfile[key]
		switch {
		case inSrc && sv != nil && jsonval.Strip(jsonval.String(sv)) != "":
			val = jsonval.Strip(jsonval.String(sv))
		case key == "email" && len(linkedEmail) > 0:
			val = jsonval.Strip(jsonval.StringOr(linkedEmail["address"], ""))
		case key == "phone" && len(linkedPhone) > 0:
			val = jsonval.Strip(jsonval.StringOr(linkedPhone["number"], ""))
		case len(linkedAddr) > 0 && jsonval.Bool(linkedAddr[key]):
			val = jsonval.Strip(jsonval.String(linkedAddr[key]))
		case inSrc:
			// Sent empty: clear it. Only an omitted field keeps the previous value.
		default:
			val = jsonval.Strip(jsonval.StringOr(prevProfile[key], ""))
		}
		profile[key] = val
	}

	if profile["country"] == "" {
		profile["country"] = "United States"
	}
	if profile["account_type"] == "" {
		profile["account_type"] = "Individual"
	}
	if profile["home_region"] == "" {
		profile["home_region"] = "US West (San Jose)"
	}
	if profile["password"] == "" {
		profile["password"] = catalog.GenerateAutoPassword()
	}
	profile["phone"] = CleanPhoneDigits(profile["phone"])
	profile["email"] = strings.ToLower(profile["email"])

	cdef := catalog.CountryDefaults(profile["country"])
	if profile["locale"] == "" {
		profile["locale"] = cdef["locale"]
	}
	// timezone_id is not defaulted from the country: empty means "align to the proxy exit IP".

	var missing []string
	for _, k := range PresetRequiredProfileFields {
		if profile[k] == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, resErr("preset missing required fields: %s", strings.Join(missing, ", "))
	}
	if !EmailRE.MatchString(profile["email"]) {
		return nil, resErr("preset email address is invalid")
	}
	if n := pyval.Len(profile["password"]); n < 8 || n > 40 {
		return nil, resErr("preset password must be 8-40 characters")
	}
	if err := catalog.CheckLocaleTimezone(profile["locale"], profile["timezone_id"]); err != nil {
		return nil, resErr("preset %s", err)
	}

	cardID := jsonval.Strip(keyOrExisting(data, existing, "card_id"))
	if cardID != "" && cardExists != nil && !cardExists(cardID) {
		return nil, resErr("payment card does not exist: %s", cardID)
	}

	var proxyURL string
	if pv, ok := data["proxy_url"]; ok {
		var err error
		// The ValueError from validate_loopback_proxy_url is passed through unchanged.
		proxyURL, err = config.ValidateLoopbackProxyURL(jsonval.StringOr(pv, ""), true, v.allowNonLocal)
		if err != nil {
			return nil, err
		}
	} else if existing != nil {
		proxyURL = jsonval.StringOr(existing["proxy_url"], "")
	} else {
		proxyURL = defaultProxy
	}

	var browserKernel string
	if kv, ok := data["browser_kernel"]; ok {
		k, err := catalog.NormalizeBrowserKernel(jsonval.StringOr(kv, ""), true)
		if err != nil {
			return nil, resErr("%s", err.Error())
		}
		browserKernel = k
	} else if existing != nil {
		browserKernel = jsonval.StringOr(existing["browser_kernel"], "")
	}

	var prevOpts map[string]any
	if len(existing) > 0 {
		prevOpts = pyval.AsMap(existing["options"])
	}
	srcOpts := data
	if o, ok := data["options"].(map[string]any); ok {
		srcOpts = o
	}
	opt := func(key string) bool {
		if x, ok := srcOpts[key]; ok {
			return jsonval.Bool(x)
		}
		if x, ok := prevOpts[key]; ok {
			return jsonval.Bool(x)
		}
		return true
	}
	options := map[string]any{
		"auto_solve_captcha":  opt("auto_solve_captcha"),
		"auto_email_verify":   opt("auto_email_verify"),
		"auto_submit_payment": opt("auto_submit_payment"),
		"auto_start_trial":    opt("auto_start_trial"),
	}

	name := jsonval.Strip(keyOrExisting(data, existing, "name"))
	if name == "" {
		name = profile["account_name"] + " · " + profile["home_region"]
	}
	description := jsonval.Strip(keyOrExisting(data, existing, "description"))

	profileAny := make(map[string]any, len(profile))
	for k, s := range profile {
		profileAny[k] = s
	}
	linked := func(id string, rec map[string]any) string {
		if len(rec) > 0 {
			return id
		}
		return ""
	}
	return map[string]any{
		"name":        jsonval.TruncRunes(name, 100),
		"description": jsonval.TruncRunes(description, 240),
		"profile":     profileAny,
		"card_id":     cardID,
		"address_id":  linked(addressID, linkedAddr),
		"email_id":       linked(emailID, linkedEmail),
		"phone_id":       linked(phoneID, linkedPhone),
		"proxy_url":      proxyURL,
		"browser_kernel": browserKernel,
		"options":        options,
	}, nil
}

// clonePreset copies the record plus its profile and options maps.
func clonePreset(p map[string]any) map[string]any {
	out := pyval.CopyMap(p)
	out["profile"] = pyval.CopyMap(pyval.AsMap(p["profile"]))
	out["options"] = pyval.CopyMap(pyval.AsMap(p["options"]))
	return out
}

// ListPresets returns copies, newest first.
func (v *ResourceVault) ListPresets() []map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	ordered := v.presets.SortedBy("created_at", true)
	out := make([]map[string]any, 0, len(ordered))
	for _, p := range ordered {
		out = append(out, clonePreset(p))
	}
	return out
}

// GetPreset returns a copy, or nil.
func (v *ResourceVault) GetPreset(presetID string) map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	if p, ok := v.presets.Get(presetID); ok && len(p) > 0 {
		return clonePreset(p)
	}
	return nil
}

// AddPreset is add_preset(data, card_exists=..., default_proxy=...); cardExists may be nil.
func (v *ResourceVault) AddPreset(data map[string]any, cardExists func(string) bool, defaultProxy string) (map[string]any, error) {
	fields, err := v.normalizePreset(data, nil, cardExists, defaultProxy, v.lockedLookups())
	if err != nil {
		return nil, err
	}
	now := jsonval.NowISO()
	entry := merge(map[string]any{"id": "prs-" + tokenHex(4)}, fields, map[string]any{"created_at": now, "updated_at": now})
	v.mu.Lock()
	defer v.mu.Unlock()
	v.presets.Set(entry["id"].(string), entry)
	if err := v.saveUnlocked(); err != nil {
		return nil, err
	}
	return clonePreset(entry), nil
}

// UpdatePreset is update_preset(preset_id, data, card_exists=..., default_proxy=...).
// cardExists is called while the vault lock is held, as in Python.
func (v *ResourceVault) UpdatePreset(presetID string, data map[string]any, cardExists func(string) bool, defaultProxy string) (map[string]any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	existing, ok := v.presets.Get(presetID)
	if !ok || len(existing) == 0 {
		return nil, notFound("preset", presetID)
	}
	fields, err := v.normalizePreset(data, existing, cardExists, defaultProxy, v.unlockedLookups())
	if err != nil {
		return nil, err
	}
	updated := merge(existing, fields, map[string]any{"updated_at": jsonval.NowISO()})
	v.presets.Set(presetID, updated)
	if err := v.saveUnlocked(); err != nil {
		return nil, err
	}
	return clonePreset(updated), nil
}

// ClonePreset copies a preset as "<name> (Copy)".
func (v *ResourceVault) ClonePreset(presetID string) (map[string]any, error) {
	v.mu.Lock()
	src, ok := v.presets.Get(presetID)
	if !ok || len(src) == 0 {
		v.mu.Unlock()
		return nil, notFound("preset", presetID)
	}
	get := func(k string) any {
		if x, ok := src[k]; ok {
			return x
		}
		return ""
	}
	payload := map[string]any{
		"name":        jsonval.String(src["name"]) + " (Copy)",
		"description": get("description"),
		"profile":     pyval.CopyMap(pyval.AsMap(src["profile"])),
		"card_id":     get("card_id"),
		"address_id":  get("address_id"),
		"email_id":    get("email_id"),
		"phone_id":       get("phone_id"),
		"proxy_url":      get("proxy_url"),
		"browser_kernel": get("browser_kernel"),
		"options":        pyval.CopyMap(pyval.AsMap(src["options"])),
	}
	v.mu.Unlock()
	return v.AddPreset(payload, nil, "")
}

// DeletePreset removes a preset.
func (v *ResourceVault) DeletePreset(presetID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, ok := v.presets.Get(presetID); !ok {
		return notFound("preset", presetID)
	}
	v.presets.Delete(presetID)
	return v.saveUnlocked()
}
