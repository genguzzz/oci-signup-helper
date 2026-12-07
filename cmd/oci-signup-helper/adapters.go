package main

import (
	"fmt"
	"log/slog"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/cards"
	"github.com/genguzzz/oci-signup-helper/internal/engine"
	"github.com/genguzzz/oci-signup-helper/internal/notify"
	"github.com/genguzzz/oci-signup-helper/internal/proxypool"
	"github.com/genguzzz/oci-signup-helper/internal/server"
)

// cardStore adapts *cards.CardVault to engine.CardStore.
type cardStore struct{ v *cards.CardVault }

func (c cardStore) GetPublic(id string) map[string]any { return c.v.GetPublic(id) }
func (c cardStore) ListCards() []map[string]any        { return c.v.ListCards() }
func (c cardStore) PurgeAll() error                    { return c.v.PurgeAll() }

// GetSecret: Python raises when a stored card cannot be decrypted; the engine treats a
// missing secret as "card no longer exists", so the failure is logged here.
func (c cardStore) GetSecret(id string) map[string]any {
	s, err := c.v.GetSecret(id)
	if err != nil {
		slog.Default().With("logger", "backend.cards").Error(fmt.Sprintf("reading card %s failed: %s", id, err))
		return nil
	}
	return s
}

func (c cardStore) MarkUsed(id string) {
	if err := c.v.MarkUsed(id); err != nil {
		slog.Default().With("logger", "backend.cards").Warn(fmt.Sprintf("mark_used failed: %s", err))
	}
}

// poolAdapter adapts *proxypool.ProxyPool to engine.ProxyPool.
type poolAdapter struct{ p *proxypool.ProxyPool }

func (a poolAdapter) ProxyEntries() []map[string]any { return a.p.ProxyEntries() }
func (a poolAdapter) Snapshot() map[string]any       { return a.p.Snapshot() }
func (a poolAdapter) TimezoneForURL(u string) string { return a.p.TimezoneForURL(u) }
func (a poolAdapter) SingBox() engine.SingBoxStatus {
	if r := a.p.Runner(); r != nil {
		return r
	}
	return nil
}

// hubAdapter adapts *notify.NotifyHub to engine.NotifyHub.
type hubAdapter struct{ h *notify.NotifyHub }

func (a hubAdapter) ChannelState(ch string) string  { return a.h.ChannelState(ch) }
func (a hubAdapter) PublicSettings() map[string]any { return a.h.PublicSettings() }
func (a hubAdapter) TaskMessage(ev, name, detail, stage string) (string, string) {
	m := notify.TaskMessage(ev, name, detail, stage)
	return m.Title, m.Body
}
func (a hubAdapter) EmitTask(ev, name, detail, stage string) (string, string, error) {
	m := notify.TaskMessage(ev, name, detail, stage)
	a.h.Emit(m)
	return m.Title, m.Body, nil
}

// panelEngine is *engine.Engine as the HTTP server sees it (server.Engine).
type panelEngine struct {
	*engine.Engine
	cards *cards.CardVault
	pool  *proxypool.ProxyPool
	hub   *notify.NotifyHub
}

var _ server.Engine = (*panelEngine)(nil)

func (p *panelEngine) UpdateTaskSchedule(taskID string, payload map[string]any) (map[string]any, error) {
	var raw any
	if payload != nil {
		raw = payload
	}
	return p.Engine.UpdateTaskSchedule(taskID, raw)
}

func (p *panelEngine) CardsListCards() ([]map[string]any, error) { return p.cards.ListCards(), nil }
func (p *panelEngine) CardsAddCard(d map[string]any) (map[string]any, error) {
	return p.cards.AddCard(d)
}
func (p *panelEngine) CardsUpdateCard(id string, d map[string]any) (map[string]any, error) {
	return p.cards.UpdateCard(id, d)
}
func (p *panelEngine) CardsDeleteCard(id string) error {
	_, err := p.cards.DeleteCard(id)
	return err
}
func (p *panelEngine) CardsImportText(text string) (map[string]any, error) {
	return p.cards.ImportText(text), nil
}

func (p *panelEngine) HasProxyPool() bool                    { return p.pool != nil }
func (p *panelEngine) PoolSnapshot() (map[string]any, error) { return p.pool.Snapshot(), nil }
func (p *panelEngine) PoolHasRunner() bool                   { return p.pool.Runner() != nil }
func (p *panelEngine) PoolTailLog(lines int) (string, error) {
	if r, ok := p.pool.Runner().(interface{ TailLog(int) string }); ok {
		return r.TailLog(lines), nil
	}
	return "", nil
}
func (p *panelEngine) PoolAddSubscription(d map[string]any) (map[string]any, error) {
	return p.pool.AddSubscription(d)
}
func (p *panelEngine) PoolUpdateSubscription(id string, d map[string]any) (map[string]any, error) {
	return p.pool.UpdateSubscription(id, d)
}
func (p *panelEngine) PoolDeleteSubscription(id string) (int, error) {
	return p.pool.DeleteSubscription(id)
}
func (p *panelEngine) PoolRefreshSubscription(id string) (map[string]any, error) {
	return p.pool.RefreshSubscription(id)
}
func (p *panelEngine) PoolImportText(text string) (map[string]any, error) {
	return p.pool.ImportText(text)
}
func (p *panelEngine) PoolTestNodes(ids []string) (map[string]any, error) {
	return p.pool.TestNodes(ids, true)
}
func (p *panelEngine) PoolDeleteFailed() (int, error)            { return p.pool.DeleteFailed() }
func (p *panelEngine) PoolDeleteNodes(ids []string) (int, error) { return p.pool.DeleteNodes(ids) }
func (p *panelEngine) PoolUpdateNode(id string, d map[string]any) (map[string]any, error) {
	return p.pool.UpdateNode(id, d)
}
func (p *panelEngine) PoolApply() (string, error) { return p.pool.Apply(), nil }

func (p *panelEngine) HasNotifyHub() bool { return p.hub != nil }
func (p *panelEngine) NotifyPublicSettings() (map[string]any, error) {
	return p.hub.PublicSettings(), nil
}
func (p *panelEngine) NotifyUpdate(d map[string]any) (map[string]any, error) { return p.hub.Update(d) }
func (p *panelEngine) NotifySendTest(ch string) (map[string]any, error)      { return p.hub.SendTest(ch) }

func (p *panelEngine) Solver() browserapi.SolverSettings           { return p.Engine.SolverSettings }
func (p *panelEngine) Subscribe() (<-chan engine.BusEvent, func()) { return p.Bus.Subscribe() }
func (p *panelEngine) Publish(name string, payload any)            { p.Bus.Publish(name, payload) }
