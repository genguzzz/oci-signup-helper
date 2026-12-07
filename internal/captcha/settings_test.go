package captcha

// Port of tests/test_solver_settings.py.

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// memStore is an in-memory SecretStore that round-trips through JSON like the encrypted store.
type memStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newMemStore() *memStore { return &memStore{data: map[string][]byte{}} }

func (m *memStore) LoadNamed(name string, v any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, ok := m.data[name]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, v)
}

func (m *memStore) SaveNamed(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.data[name] = raw
	m.mu.Unlock()
	return nil
}

const (
	envKey   = "sk-env-1234567890"
	newKey   = "sk-new-abcdefghijkl"
	testKey  = "sk-test-1234567890"
	otherKey = "sk-other-1234567890"
	envBase  = "http://127.0.0.1:9/v1"
)

func envConfig(base, key string) SettingsConfig {
	if base == "" {
		base = envBase
	}
	if key == "" {
		key = envKey
	}
	return SettingsConfig{Provider: "openai", APIBase: base, APIKey: key, Model: "m1", MaxRounds: 4, SolveEnabled: true}
}

func emptySolver() *Solver { return NewSolver(NewBridge(), NewVisionClient("", "", "", "auto", ""), 5) }

func openSettings(t *testing.T, cfg SettingsConfig, store *memStore) (*memStore, *Solver, *Settings) {
	t.Helper()
	if store == nil {
		store = newMemStore()
	}
	solver := emptySolver()
	s, err := NewSettings(store, cfg, solver)
	if err != nil {
		t.Fatal(err)
	}
	return store, solver, s
}

func client(s *Solver) *VisionClient { return s.Client().(*VisionClient) }

func TestEnvDefaultsHideTheKey(t *testing.T) {
	_, solver, s := openSettings(t, envConfig("", ""), nil)
	pub := s.PublicSettings()
	want := map[string]any{"enabled": true, "provider": "openai", "api_base": envBase, "model": "m1", "max_rounds": 4,
		"has_key": true, "key_hint": "sk-…7890", "ready": true, "source": "env"}
	if !reflect.DeepEqual(pub, want) {
		t.Fatal(pub)
	}
	raw, _ := json.Marshal(pub)
	if strings.Contains(string(raw), envKey) || !solver.Ready() || client(solver).Model() != "m1" {
		t.Fatal("key leaked or solver not ready")
	}
}

func TestNoEnvConfigIsNotReady(t *testing.T) {
	_, solver, s := openSettings(t, SettingsConfig{MaxRounds: 5}, nil)
	pub := s.PublicSettings()
	if pub["ready"] != false || pub["enabled"] != true || pub["has_key"] != false || solver.Ready() {
		t.Fatal(pub)
	}
}

func TestModelUpdatePersistsEncrypted(t *testing.T) {
	cfg := envConfig("", "")
	store, solver, s := openSettings(t, cfg, nil)
	if _, err := s.Update(map[string]any{"model": "m2"}); err != nil {
		t.Fatal(err)
	}
	if client(solver).Model() != "m2" || s.PublicSettings()["source"] != "panel" {
		t.Fatal("not applied")
	}
	_, fresh, reloaded := openSettings(t, cfg, store)
	if reloaded.PublicSettings()["model"] != "m2" || client(fresh).Model() != "m2" {
		t.Fatal("not persisted")
	}
}

func TestAPIKeyStaysWriteOnly(t *testing.T) {
	_, solver, s := openSettings(t, envConfig("", ""), nil)
	if _, err := s.Update(map[string]any{"api_key": newKey}); err != nil {
		t.Fatal(err)
	}
	pub := s.PublicSettings()
	raw, _ := json.Marshal(pub)
	if pub["has_key"] != true || pub["key_hint"] != "sk-…ijkl" || strings.Contains(string(raw), newKey) ||
		client(solver).APIKey != newKey || !strings.Contains(strings.Join(s.Secrets(), ","), newKey) {
		t.Fatal(pub)
	}
}

func TestAPIBaseChangeRequiresAKey(t *testing.T) {
	_, solver, s := openSettings(t, envConfig("", ""), nil)
	before := s.PublicSettings()
	nb := "http://127.0.0.1:9/v2"
	var se *SettingsError
	if _, err := s.Update(map[string]any{"api_base": nb}); !errors.As(err, &se) {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.PublicSettings(), before) || client(solver).APIBase != envBase {
		t.Fatal("state changed")
	}
	if _, err := s.Update(map[string]any{"api_base": nb, "api_key": newKey}); err != nil || client(solver).APIBase != nb {
		t.Fatal(err)
	}
}

func TestInvalidSettingsLeaveStateUnchanged(t *testing.T) {
	for _, patch := range []map[string]any{
		{"provider": "auto"}, {"provider": "foo"}, {"max_rounds": 0.0}, {"max_rounds": 11.0}, {"max_rounds": "x"},
		{"model": "has space"}, {"api_base": "ftp://x"},
	} {
		_, _, s := openSettings(t, envConfig("", ""), nil)
		before := s.PublicSettings()
		var se *SettingsError
		if _, err := s.Update(patch); !errors.As(err, &se) {
			t.Fatalf("%v: %v", patch, err)
		}
		if !reflect.DeepEqual(s.PublicSettings(), before) {
			t.Fatal(patch)
		}
	}
}

func TestDisableAndEnable(t *testing.T) {
	_, solver, s := openSettings(t, envConfig("", ""), nil)
	_, _ = s.Update(map[string]any{"enabled": false})
	if solver.Ready() || s.PublicSettings()["ready"] != false {
		t.Fatal("still ready")
	}
	_, _ = s.Update(map[string]any{"enabled": true})
	if !solver.Ready() || s.PublicSettings()["ready"] != true {
		t.Fatal("not ready")
	}
}

func TestRevertingModelToEnvClearsPanelSource(t *testing.T) {
	_, _, s := openSettings(t, envConfig("", ""), nil)
	_, _ = s.Update(map[string]any{"model": "m2"})
	_, _ = s.Update(map[string]any{"model": "m1"})
	if s.PublicSettings()["source"] != "env" {
		t.Fatal(s.PublicSettings()["source"])
	}
}

type modelsServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*http.Request
	status   int
	payload  any
}

func newModelsServer() *modelsServer {
	m := &modelsServer{status: 200, payload: map[string]any{"data": []any{map[string]any{"id": "b"}, map[string]any{"id": "a"}, map[string]any{"id": "a"}, map[string]any{"x": 1}}}}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.requests = append(m.requests, r.Clone(r.Context()))
		status, payload := m.status, m.payload
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(payload)
	}))
	return m
}

func TestListModelsOpenAI(t *testing.T) {
	srv := newModelsServer()
	defer srv.Close()
	_, _, s := openSettings(t, envConfig(srv.URL+"/v1", testKey), nil)
	got, err := s.ListModels(map[string]any{})
	if err != nil || !reflect.DeepEqual(got, []string{"a", "b"}) || len(srv.requests) != 1 ||
		srv.requests[0].URL.Path != "/v1/models" || srv.requests[0].Header.Get("Authorization") != "Bearer "+testKey {
		t.Fatal(got, err)
	}
}

func TestListModelsAnthropic(t *testing.T) {
	srv := newModelsServer()
	defer srv.Close()
	_, _, s := openSettings(t, envConfig(srv.URL+"/v1", testKey), nil)
	got, err := s.ListModels(map[string]any{"provider": "anthropic"})
	h := srv.requests[0].Header
	if err != nil || !reflect.DeepEqual(got, []string{"a", "b"}) || h.Get("x-api-key") != testKey ||
		h.Get("anthropic-version") != "2023-06-01" || h.Get("Authorization") != "" {
		t.Fatal(got, err, h)
	}
}

func TestListModelsDoesNotSendStoredKeyToAnotherBase(t *testing.T) {
	primary, other := newModelsServer(), newModelsServer()
	defer primary.Close()
	defer other.Close()
	_, solver, s := openSettings(t, envConfig(primary.URL+"/v1", testKey), nil)
	before := s.PublicSettings()
	secrets := s.Secrets()
	base, key := client(solver).APIBase, client(solver).APIKey
	var se *SettingsError
	if _, err := s.ListModels(map[string]any{"api_base": other.URL + "/v1"}); !errors.As(err, &se) || len(other.requests) != 0 {
		t.Fatal(err)
	}
	got, err := s.ListModels(map[string]any{"api_base": other.URL + "/v1", "api_key": otherKey})
	if err != nil || !reflect.DeepEqual(got, []string{"a", "b"}) || len(other.requests) != 1 ||
		other.requests[0].Header.Get("Authorization") != "Bearer "+otherKey {
		t.Fatal(got, err)
	}
	if !reflect.DeepEqual(s.PublicSettings(), before) || !reflect.DeepEqual(s.Secrets(), secrets) ||
		client(solver).APIBase != base || client(solver).APIKey != key {
		t.Fatal("state changed")
	}
}

func TestListModelsReportsHTTPAndPayloadErrors(t *testing.T) {
	srv := newModelsServer()
	defer srv.Close()
	srv.status, srv.payload = 401, map[string]any{"error": "unauthorized"}
	_, _, s := openSettings(t, envConfig(srv.URL+"/v1", testKey), nil)
	if _, err := s.ListModels(map[string]any{}); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatal(err)
	}
	srv.mu.Lock()
	srv.status, srv.payload = 200, map[string]any{}
	srv.mu.Unlock()
	var se *SettingsError
	if _, err := s.ListModels(map[string]any{}); !errors.As(err, &se) {
		t.Fatal(err)
	}
}
