package engine

// Interfaces for the engine's collaborators. The concrete types live in internal/cards,
// internal/resources, internal/proxypool, internal/notify and internal/sysinfo; cmd wires them.
// Keeping them as interfaces lets tests use fakes, as the Python tests do.

// CardStore is the part of cards.CardVault the engine uses.
type CardStore interface {
	GetPublic(cardID string) M // nil when not found
	GetSecret(cardID string) M // nil when not found
	ListCards() []M
	MarkUsed(cardID string)
	PurgeAll() error
}

// ResourceStore is the part of resources.ResourceVault the engine uses.
type ResourceStore interface {
	ListPresets() []M
	GetPreset(id string) M
	AddPreset(data M, cardExists func(string) bool, defaultProxy string) (M, error)
	UpdatePreset(id string, data M, cardExists func(string) bool, defaultProxy string) (M, error)
	ClonePreset(id string) (M, error)
	DeletePreset(id string) error

	ListAddresses() []M
	AddAddress(data M) (M, error)
	UpdateAddress(id string, data M) (M, error)
	DeleteAddress(id string) error
	FindOrCreateAddress(data M) (M, error)

	ListPhones() []M
	AddPhone(data M) (M, error)
	UpdatePhone(id string, data M) (M, error)
	DeletePhone(id string) error
	FindOrCreatePhone(number, label string) (M, error)

	ListEmails() []M
	GetEmail(id string) M
	AddEmail(data M) (M, error)
	UpdateEmail(id string, data M) (M, error)
	DeleteEmail(id string) error
	FindOrCreateEmail(address, label string) (M, error)
	RecordEmailCheck(id, notice string) (M, error)

	PurgeAll() error
}

// SingBoxStatus is the runner surface (ProxyPool.runner).
type SingBoxStatus interface {
	Status() M
	Available() bool
}

// ProxyPool is the part of proxypool.ProxyPool the engine uses.
type ProxyPool interface {
	ProxyEntries() []M
	Snapshot() M
	TimezoneForURL(url string) string
	// SingBox returns the runner, or nil when sing-box is not installed (Python pool.runner is None).
	SingBox() SingBoxStatus
}

// NotifyHub is the part of notify.NotifyHub the engine uses.
type NotifyHub interface {
	ChannelState(channel string) string
	PublicSettings() M
	// EmitTask builds notify.task_message(event, task_name, detail, stage) and emits it;
	// it returns the message title and body (used for the env Telegram bot fallback).
	EmitTask(event, taskName, detail, stage string) (title, body string, err error)
	// TaskMessage only builds the message (title, body).
	TaskMessage(event, taskName, detail, stage string) (title, body string)
}

// SystemInfo is sysinfo.SystemStatus.
type SystemInfo interface {
	Snapshot(sessions []M, maxSessions int, singbox M) M
	FileCacheBytes() (int64, bool)
}

// CacheTrimmer is cache_trim.CacheTrimmer.
type CacheTrimmer interface {
	Last() M
	TrimNow(reason string) M
	ScheduleWhenIdle()
	StartBackground()
	Cancel()
}

// ProbeFunc is proxy_pool.probe_proxy.
type ProbeFunc func(url string) M
