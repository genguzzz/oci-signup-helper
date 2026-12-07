// Package browserapi is the contract between the task engine (internal/engine, internal/server)
// and the browser automation (internal/browser). It mirrors the Python BrowserManager /
// FormSession surface in backend/browser_manager.py and backend/browser_engine.py.
//
// JSON shapes must stay identical to the Python ones: the Vue SPA and the stored run records
// read them unchanged.
package browserapi

import "encoding/json"

// Stage ids, in order. stage1_captcha is a legacy alias of stage1_basic (see CanonicalStage).
var Stages = []string{
	"stage1_basic",
	"stage1_email",
	"stage2_account",
	"stage2_address",
	"stage3_payment",
	"stage3_submit",
}

var legacyStageAliases = map[string]string{"stage1_captcha": "stage1_basic"}

// CanonicalStage maps legacy stage ids to current ones (backend/stage_state.py canonical_stage).
func CanonicalStage(id string) string {
	if v, ok := legacyStageAliases[id]; ok {
		return v
	}
	return id
}

// Profile is a task profile: the string fields in backend/engine.py PROFILE_FIELDS.
type Profile map[string]string

// Card is the decrypted card the payment stage types (CardVault.get_secret): number, cvv,
// exp_month, exp_year, brand, holder names, ... Kept in memory only.
type Card map[string]any

// Options are the task options: auto_solve_captcha, auto_email_verify, auto_submit_payment,
// auto_start_trial (bools).
type Options map[string]any

// StartRequest starts one browser session (BrowserManager.start).
type StartRequest struct {
	TaskID     string
	RunID      string
	StartStage string // "" = first stage; legacy ids allowed
	Profile    Profile
	Card       Card
	Options    Options
	// ProxyURL is the session proxy. UseDefaultProxy=true means "not given" (Python proxy_url=None):
	// the manager's default proxy applies.
	ProxyURL        string
	UseDefaultProxy bool
}

// State is BrowserState.to_dict(): the session snapshot the panel and the run records use.
// Nested objects stay generic maps so their keys match the Python dicts exactly.
type State struct {
	TaskID          string                    `json:"task_id"`
	RunID           string                    `json:"run_id"`
	Status          string                    `json:"status"` // idle | starting | running | paused | awaiting_human | completed | failed | stopped | error | closed
	Detail          string                    `json:"detail"`
	CurrentStage    string                    `json:"current_stage"`
	CompletedStages []string                  `json:"completed_stages"`
	StageStates     map[string]map[string]any `json:"stage_states"`
	Blocker         map[string]any            `json:"blocker"`
	NetworkErrors   []map[string]any          `json:"network_errors"`
	Screenshots     []map[string]any          `json:"screenshots"`
	Log             []map[string]any          `json:"log"`
	UpdatedAt       string                    `json:"updated_at"`
	NovncURL        string                    `json:"novnc_url"`
	Display         string                    `json:"display"`
	ProxyURL        string                    `json:"proxy_url"`
	FilledFields    []string                  `json:"filled_fields"`
	CaptchaPresent  bool                      `json:"captcha_present"`
	CaptchaSolved   bool                      `json:"captcha_solved"`
	ResultSummary   string                    `json:"result_summary"`
	Error           string                    `json:"error"`
	HasScreenshot   bool                      `json:"has_screenshot"`
	// Extra holds any further keys BrowserState.to_dict() emits (copy them verbatim).
	Extra map[string]any `json:"-"`
}

// StateListener receives every state change of every session (Python on_state callback);
// the engine persists runs and pushes SSE events from it.
type StateListener func(State)

// MailLocator finds the verification link (backend/mail_locator.py), implemented in internal/browser.
// since is a millisecond timestamp or a lookback in seconds, as in Python.
type MailLocator interface {
	WaitForVerificationLink(email, since string, timeoutSeconds int) (string, error)
}

// SecretStore is the encrypted named-state store (backend/store.py save_named / load_named),
// implemented in internal/store. Used by the solver settings in internal/browser.
type SecretStore interface {
	LoadNamed(name string, v any) (found bool, err error)
	SaveNamed(name string, v any) error
}

// Manager is the BrowserManager surface the engine and server use.
type Manager interface {
	Start(req StartRequest) (State, error)
	Stop(taskID string) (State, error)
	Pause(taskID string) (State, error)
	Resume(taskID string, advance bool) (State, error)
	RetryStage(taskID, stageID string) (State, error)
	SkipStage(taskID, stageID string) (State, error)
	Focus(taskID string) (State, error)
	ProvideVerificationLink(taskID, url string) bool
	InspectLive(taskID string) (map[string]any, error)
	// DebugAction is the loopback-only live debugger (backend/live_debugger.py).
	DebugAction(taskID string, payload map[string]any) (map[string]any, error)
	TakeMilestoneScreenshot(taskID, label, caption string) (map[string]any, error)
	ScreenshotBytes(taskID string) []byte
	Snapshot(taskID string) State
	SessionsSnapshot() []State
	ActiveTaskIDs() []string
	ActiveCount() int
	MaxConcurrent() int
	CanStartMore() bool
	HasSession(taskID string) bool
	// VNCDisplay returns the per-session X display and its VNC port for the noVNC proxy.
	VNCDisplay(taskID string) (display string, vncPort int, ok bool)
	Shutdown()
}

// MarshalJSON emits the fixed fields plus any Extra keys (e.g. "focused" in
// BrowserManager.sessions_snapshot()), so a State serialises exactly like the Python dict.
// Added by the browser half (additive).
func (s State) MarshalJSON() ([]byte, error) {
	type plain State
	base, err := json.Marshal(plain(s))
	if err != nil || len(s.Extra) == 0 {
		return base, err
	}
	merged := map[string]json.RawMessage{}
	if err := json.Unmarshal(base, &merged); err != nil {
		return nil, err
	}
	for k, v := range s.Extra {
		if _, fixed := merged[k]; fixed {
			continue
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		merged[k] = raw
	}
	return json.Marshal(merged)
}

// ManagerExtras is the rest of the Python BrowserManager surface the server and engine use
// (active_task_id, display_pool, vnc_display(...).vnc_socket, VirtualDisplay.note_input,
// owns_current_thread). The browser Manager implements it; callers type-assert.
// Added by the browser half (additive).
type ManagerExtras interface {
	// ActiveTaskID is the focused active session, else the first active one, else "".
	ActiveTaskID() string
	// HasDisplayPool reports per-session displays (Python: browser.display_pool is not None).
	HasDisplayPool() bool
	// VNCSocket returns the unix socket of taskID's VNC server (restarting a dead x11vnc).
	VNCSocket(taskID string) (path string, ok bool)
	// NoteVNCInput records operator keyboard / mouse input through the live view, which keeps a
	// waiting session from being released as idle.
	NoteVNCInput(taskID string)
	// OwnsCurrentGoroutine is true when called from a session's own goroutine (e.g. inside a
	// StateListener); the engine must then hand work that stops or starts sessions to another
	// goroutine.
	OwnsCurrentGoroutine() bool
}
