package browserapi

import "encoding/json"

// Additive helpers and optional interfaces used by the platform half (engine/server).
//
// Empty task ids keep their Python meaning on Manager methods: Stop("") stops every session,
// Snapshot("") / Pause("") / ScreenshotBytes("") resolve the focused (else first active, else
// newest) session, and Snapshot returns the idle snapshot when there is none.

// StateMap renders a State exactly like BrowserState.to_dict(): the tagged fields plus Extra,
// with nil slices/maps as empty JSON arrays/objects.
func StateMap(s State) map[string]any {
	if s.CompletedStages == nil {
		s.CompletedStages = []string{}
	}
	if s.StageStates == nil {
		s.StageStates = map[string]map[string]any{}
	}
	if s.NetworkErrors == nil {
		s.NetworkErrors = []map[string]any{}
	}
	if s.Screenshots == nil {
		s.Screenshots = []map[string]any{}
	}
	if s.Log == nil {
		s.Log = []map[string]any{}
	}
	if s.FilledFields == nil {
		s.FilledFields = []string{}
	}
	raw, _ := json.Marshal(s)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	if s.Blocker == nil {
		out["blocker"] = nil
	}
	for k, v := range s.Extra {
		out[k] = v
	}
	return out
}

// ActiveTaskReporter is BrowserManager.active_task_id (focused active session, else first active).
type ActiveTaskReporter interface {
	ActiveTaskID() string
}

// DisplayPoolReporter reports whether per-session displays are in use (BrowserManager.display_pool
// is not None); the panel then offers the live view for every session.
type DisplayPoolReporter interface {
	HasDisplayPool() bool
}

// MailChecker is MailLocator.locate_verification_mail: a one-shot mailbox check returning the
// Python result dict (found, notice, ...). Used by the panel's "check mail" buttons.
type MailChecker interface {
	LocateVerificationMail(email string) (map[string]any, error)
}

// SolverSettings is backend/solver_settings.py SolverSettings as the engine and server use it.
type SolverSettings interface {
	PublicSettings() map[string]any
	Ready() bool
	Secrets() []string
	Update(data map[string]any) (map[string]any, error)
	ListModels(data map[string]any) ([]string, error)
}

// SolverSettingsError marks validation errors from SolverSettings (Python SolverSettingsError,
// HTTP 400). Implementations return an error whose concrete type has this method.
type SolverSettingsError interface {
	error
	SolverSettingsError()
}
