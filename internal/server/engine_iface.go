package server

import (
	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/engine"
)

// Engine is every TaskEngine call backend/server.py makes, plus flattened access to the
// engine's collaborators (engine.cards, engine.proxy_pool, engine.notify_hub,
// engine.solver_settings, engine.bus). Methods follow the engine porting convention: Python
// positional+keyword args in Python order, dicts as map[string]any, and an error last.
//
// The collaborator calls are flattened (Cards*, Pool*, Notify*) so this package needs no
// concrete type from internal/cards, internal/proxypool or internal/notify, and the engine
// never has to import this package.
type Engine interface {
	BootstrapSnapshot() (map[string]any, error)
	Events() ([]map[string]any, error)
	SystemStatus() (map[string]any, error)
	TrimCache() (map[string]any, error)
	// SetSchedulerEnabled is the global switch for all task schedules.
	SetSchedulerEnabled(enabled bool) (map[string]any, error)

	// Tasks
	ListTasks() ([]map[string]any, error)
	GetTask(taskID string) (map[string]any, error)
	GetTaskRuns(taskID string) ([]map[string]any, error)
	GetTaskRun(taskID, runID string) (map[string]any, error)
	ListRunHistory() ([]map[string]any, error)
	CreateTask(payload map[string]any) (map[string]any, error)
	UpdateTask(taskID string, payload map[string]any) (map[string]any, error)
	DeleteTask(taskID string) error
	StartTask(taskID, startStage, trigger string) (map[string]any, error)
	StopTask(taskID string) (map[string]any, error)
	PauseTask(taskID string) (map[string]any, error)
	ResumeTask(taskID string, advance bool) (map[string]any, error)
	RetryTaskStage(taskID, stageID string) (map[string]any, error)
	SkipTaskStage(taskID, stageID string) (map[string]any, error)
	CaptureTaskScreenshot(taskID, label, caption string) (map[string]any, error)
	UpdateTaskSchedule(taskID string, schedulePayload map[string]any) (map[string]any, error)
	TaskToPreset(taskID, name, description string, extractResources bool) (map[string]any, error)
	CloneTask(taskID string) (map[string]any, error)
	OpenTaskLink(taskID, url string) (map[string]any, error)
	CheckEmailArrival(taskID string) (map[string]any, error)
	FocusBrowserSession(taskID string) (map[string]any, error)
	PurgeAll(includeCards, includeResources bool) (map[string]any, error)

	// Presets
	ListPresets() ([]map[string]any, error)
	GetPreset(presetID string) (map[string]any, error)
	CreatePreset(payload map[string]any) (map[string]any, error)
	UpdatePreset(presetID string, payload map[string]any) (map[string]any, error)
	DeletePreset(presetID string) error
	ClonePreset(presetID string) (map[string]any, error)
	// CreateTaskFromPreset: overrides is the request body (Python overrides=body).
	CreateTaskFromPreset(presetID string, overrides map[string]any) (map[string]any, error)

	// Resource vaults
	ListAddresses() ([]map[string]any, error)
	AddAddress(payload map[string]any) (map[string]any, error)
	UpdateAddress(addrID string, payload map[string]any) (map[string]any, error)
	DeleteAddress(addrID string) error
	ListPhones() ([]map[string]any, error)
	AddPhone(payload map[string]any) (map[string]any, error)
	UpdatePhone(phoneID string, payload map[string]any) (map[string]any, error)
	DeletePhone(phoneID string) error
	ListEmails() ([]map[string]any, error)
	AddEmail(payload map[string]any) (map[string]any, error)
	UpdateEmail(emailID string, payload map[string]any) (map[string]any, error)
	DeleteEmail(emailID string) error
	// CheckEmailResource returns {"email": ..., "result": ...}.
	CheckEmailResource(emailID string) (map[string]any, error)

	// Custom proxies
	ListProxies() ([]map[string]any, error)
	AddProxy(data map[string]any) (map[string]any, error)
	DeleteProxy(proxyID string) error
	TestProxy(url string) (map[string]any, error)

	// engine.cards (cards.CardVault)
	CardsListCards() ([]map[string]any, error)
	CardsAddCard(data map[string]any) (map[string]any, error)
	CardsUpdateCard(cardID string, data map[string]any) (map[string]any, error)
	CardsDeleteCard(cardID string) error
	CardsImportText(text string) (map[string]any, error)

	// engine.proxy_pool (proxypool.ProxyPool). HasProxyPool=false is Python proxy_pool None.
	HasProxyPool() bool
	PoolSnapshot() (map[string]any, error)
	// PoolHasRunner is "pool.runner is not None" (sing-box binary found).
	PoolHasRunner() bool
	// PoolTailLog is pool.runner.tail_log(lines); only called when PoolHasRunner.
	PoolTailLog(lines int) (string, error)
	PoolAddSubscription(data map[string]any) (map[string]any, error)
	PoolUpdateSubscription(subID string, data map[string]any) (map[string]any, error)
	PoolDeleteSubscription(subID string) (int, error)
	PoolRefreshSubscription(subID string) (map[string]any, error)
	PoolImportText(text string) (map[string]any, error)
	// PoolTestNodes: ids nil means Python None (all nodes).
	PoolTestNodes(ids []string) (map[string]any, error)
	PoolDeleteFailed() (int, error)
	PoolDeleteNodes(ids []string) (int, error)
	PoolUpdateNode(nodeID string, data map[string]any) (map[string]any, error)
	// PoolApply is pool.apply(): "" on success, else the error text.
	PoolApply() (string, error)

	// engine.notify_hub (notify.NotifyHub). HasNotifyHub=false is Python notify_hub None.
	HasNotifyHub() bool
	NotifyPublicSettings() (map[string]any, error)
	NotifyUpdate(data map[string]any) (map[string]any, error)
	NotifySendTest(channel string) (map[string]any, error)

	// Solver is engine.solver_settings; nil when the browser is disabled. (Not named
	// SolverSettings: *engine.Engine has an exported field of that name.)
	Solver() browserapi.SolverSettings

	// engine.bus
	Subscribe() (<-chan engine.BusEvent, func())
	Publish(name string, payload any)
}
