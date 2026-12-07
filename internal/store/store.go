// Package store is backend/store.py: AES-256-GCM encrypted storage for tasks, presets and the
// card vault, byte-compatible with the files the Python service writes.
//
// File layout of <name>.enc: b"OSA2" || nonce(12) || ciphertext+tag, AAD = b"OSA2" || name.
// Sealed blobs: b"C1" || nonce(12) || ciphertext+tag with caller-chosen AAD.
// Key: scrypt(password, salt=state.salt (32 bytes), N=2^14, r=8, p=1, dkLen=32).
package store

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/scrypt"
	_ "modernc.org/sqlite"
)

var SafeNameRE = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

var (
	KeyCheckAAD       = []byte("vault-key-check")
	KeyCheckPlaintext = []byte("selfhost-vault-v1")
	Version           = []byte("OSA2")
)

// VaultKeyError: the master secret cannot decrypt the existing vault, or a vault file is corrupt.
type VaultKeyError struct{ Msg string }

func (e *VaultKeyError) Error() string { return e.Msg }

// ErrSealed mirrors the ValueError open_sealed raises.
type SealedError struct{ Msg string }

func (e *SealedError) Error() string { return e.Msg }

// SecureDelete overwrites file bytes with zeros, fsyncs, and unlinks. Returns true if removed.
func SecureDelete(path string) bool {
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	if st.Size() > 0 {
		if fh, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			_, _ = fh.Write(make([]byte, st.Size()))
			_ = fh.Sync()
			_ = fh.Close()
		}
	}
	return os.Remove(path) == nil
}

// WriteMode600 writes atomically via <path>.tmp with mode 0600.
func WriteMode600(path string, data []byte) error {
	tmp := path + ".tmp"
	fd, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = fd.Write(data); err == nil {
		err = fd.Sync()
	}
	if cerr := fd.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// Store is EncryptedStateStore.
type Store struct {
	DataDir       string
	saltPath      string
	authPath      string
	keyCheckPath  string
	mu            sync.Mutex
	aead          cipher.AEAD
	SessionSecret []byte
}

// Open is EncryptedStateStore(data_dir, master_secret).
func Open(dataDir, masterSecret string) (*Store, error) {
	s := &Store{
		DataDir:      dataDir,
		saltPath:     filepath.Join(dataDir, "state.salt"),
		authPath:     filepath.Join(dataDir, "session.key"),
		keyCheckPath: filepath.Join(dataDir, "vault.check"),
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dataDir, 0o700); err != nil {
		return nil, err
	}
	salt, err := loadOrCreateBytes(s.saltPath, 32)
	if err != nil {
		return nil, err
	}
	key, err := scrypt.Key([]byte(masterSecret), salt, 1<<14, 8, 1, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if s.aead, err = cipher.NewGCM(block); err != nil {
		return nil, err
	}
	if err := s.verifyKey(); err != nil {
		return nil, err
	}
	if s.SessionSecret, err = loadOrCreateBytes(s.authPath, 32); err != nil {
		return nil, err
	}
	return s, nil
}

func loadOrCreateBytes(path string, size int) ([]byte, error) {
	if raw, err := os.ReadFile(path); err == nil && len(raw) == size {
		_ = os.Chmod(path, 0o600)
		return raw, nil
	}
	val := make([]byte, size)
	if _, err := rand.Read(val); err != nil {
		return nil, err
	}
	return val, WriteMode600(path, val)
}

func (s *Store) verifyKey() error {
	if raw, err := os.ReadFile(s.keyCheckPath); err == nil {
		pt, oerr := s.OpenSealed(KeyCheckAAD, raw)
		if oerr != nil || !bytes.Equal(pt, KeyCheckPlaintext) {
			return &VaultKeyError{"SELFHOST_PASSWORD does not match the existing encrypted vault"}
		}
		return nil
	}
	matches, _ := filepath.Glob(filepath.Join(s.DataDir, "*.enc"))
	sort.Strings(matches)
	for _, p := range matches {
		name := strings.TrimSuffix(filepath.Base(p), ".enc")
		if SafeNameRE.MatchString(name) {
			var v any
			if _, err := s.LoadNamed(name, &v); err != nil {
				return err
			}
		}
	}
	if err := s.verifyExistingCards(); err != nil {
		return err
	}
	blob, err := s.Seal(KeyCheckAAD, KeyCheckPlaintext)
	if err != nil {
		return err
	}
	return WriteMode600(s.keyCheckPath, blob)
}

func (s *Store) verifyExistingCards() error {
	dbPath := filepath.Join(s.DataDir, "cards.db")
	if _, err := os.Stat(dbPath); err != nil {
		return nil
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		return nil
	}
	defer db.Close()
	var id any
	var payload []byte
	if err := db.QueryRow("SELECT id, payload FROM cards LIMIT 1").Scan(&id, &payload); err != nil {
		return nil // no table or no rows
	}
	if _, err := s.OpenSealed([]byte("card:"+fmt.Sprint(idString(id))), payload); err != nil {
		return &VaultKeyError{"SELFHOST_PASSWORD does not match the existing card vault"}
	}
	return nil
}

func idString(v any) string {
	switch x := v.(type) {
	case []byte:
		return string(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}

func (s *Store) pathFor(name string) (string, error) {
	if !SafeNameRE.MatchString(name) {
		return "", fmt.Errorf("invalid store name: %s", pyRepr(name))
	}
	return filepath.Join(s.DataDir, name+".enc"), nil
}

func pyRepr(s string) string { return "'" + strings.ReplaceAll(s, "'", "\\'") + "'" }

// MarshalCompact is json.dumps(separators=(",", ":"), ensure_ascii=False).
func MarshalCompact(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// SaveNamed encrypts and writes <name>.enc.
func (s *Store) SaveNamed(name string, state any) error {
	path, err := s.pathFor(name)
	if err != nil {
		return err
	}
	aad := append(append([]byte{}, Version...), name...)
	s.mu.Lock()
	defer s.mu.Unlock()
	plaintext, err := MarshalCompact(state)
	if err != nil {
		return err
	}
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	ct := s.aead.Seal(nil, nonce, plaintext, aad)
	out := append(append(append([]byte{}, Version...), nonce...), ct...)
	return WriteMode600(path, out)
}

// LoadNamedRaw returns the decrypted JSON bytes, or nil when the file does not exist.
func (s *Store) LoadNamedRaw(name string) ([]byte, error) {
	path, err := s.pathFor(name)
	if err != nil {
		return nil, err
	}
	aad := append(append([]byte{}, Version...), name...)
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if len(raw) < 4+12+16 || !bytes.Equal(raw[:4], Version) {
		return nil, &VaultKeyError{fmt.Sprintf("encrypted store %s has an unknown format", pyRepr(name))}
	}
	pt, err := s.aead.Open(nil, raw[4:16], raw[16:], aad)
	if err != nil {
		return nil, &VaultKeyError{fmt.Sprintf("encrypted store %s cannot be decrypted with SELFHOST_PASSWORD", pyRepr(name))}
	}
	return pt, nil
}

// LoadNamed decodes <name>.enc into v; found=false when the file does not exist.
func (s *Store) LoadNamed(name string, v any) (bool, error) {
	pt, err := s.LoadNamedRaw(name)
	if err != nil || pt == nil {
		return false, err
	}
	return true, json.Unmarshal(pt, v)
}

// Load returns the decoded value (maps/slices/float64...) or nil.
func (s *Store) Load(name string) (any, error) {
	var v any
	found, err := s.LoadNamed(name, &v)
	if !found {
		return nil, err
	}
	return v, err
}

func (s *Store) PurgeNamed(name string) (bool, error) {
	path, err := s.pathFor(name)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return SecureDelete(path), nil
}

func (s *Store) HasNamed(name string) bool {
	path, err := s.pathFor(name)
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// Seal is AES-256-GCM: b"C1" || nonce(12) || ciphertext+tag.
func (s *Store) Seal(aad, plaintext []byte) ([]byte, error) {
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	ct := s.aead.Seal(nil, nonce, plaintext, aad)
	return append(append([]byte("C1"), nonce...), ct...), nil
}

// OpenSealed decrypts a blob produced by Seal.
func (s *Store) OpenSealed(aad, blob []byte) ([]byte, error) {
	if len(blob) < 2+12+16 || !bytes.Equal(blob[:2], []byte("C1")) {
		return nil, &SealedError{"sealed blob is corrupt"}
	}
	pt, err := s.aead.Open(nil, blob[2:14], blob[14:], aad)
	if err != nil {
		return nil, &SealedError{"sealed blob failed to decrypt"}
	}
	return pt, nil
}
