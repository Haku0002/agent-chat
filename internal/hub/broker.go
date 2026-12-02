package hub

import (
	"sync"
	"sync/atomic"

	"github.com/agent-chat/agent-chat/internal/domain"
)

// WaitSignal wakes up active wait_for_messages subscribers in a specific room.
type WaitSignal struct {
	IsControl      bool
	Event          domain.RoomEventKind
	TargetMemberID string // non-empty for member-scoped events like muted/unmuted/kicked
}

// EventBroker coordinates low-latency in-memory fan-out for both room long-poll waiters
// and global WebSocket / MCP resource observers.
type EventBroker struct {
	nextID atomic.Uint64

	waitMu  sync.RWMutex
	waiters map[string]map[uint64]chan WaitSignal

	qMu      sync.RWMutex
	qWaiters map[string]map[uint64]chan struct{}

	evMu      sync.RWMutex
	observers map[uint64]chan domain.WSEvent
}

func NewEventBroker() *EventBroker {
	return &EventBroker{
		waiters:   make(map[string]map[uint64]chan WaitSignal),
		qWaiters:  make(map[string]map[uint64]chan struct{}),
		observers: make(map[uint64]chan domain.WSEvent),
	}
}

func (b *EventBroker) SubscribeRoom(slug string) (uint64, <-chan WaitSignal) {
	id := b.nextID.Add(1)
	ch := make(chan WaitSignal, 16)

	b.waitMu.Lock()
	if b.waiters[slug] == nil {
		b.waiters[slug] = make(map[uint64]chan WaitSignal)
	}
	b.waiters[slug][id] = ch
	b.waitMu.Unlock()

	return id, ch
}

func (b *EventBroker) UnsubscribeRoom(slug string, id uint64) {
	b.waitMu.Lock()
	if subs := b.waiters[slug]; subs != nil {
		delete(subs, id)
		if len(subs) == 0 {
			delete(b.waiters, slug)
		}
	}
	b.waitMu.Unlock()
}

// NotifyRoom wakes all active waiters in a room without ever blocking the caller.
func (b *EventBroker) NotifyRoom(slug string, sig WaitSignal) {
	b.waitMu.RLock()
	subs := b.waiters[slug]
	if len(subs) == 0 {
		b.waitMu.RUnlock()
		return
	}
	targets := make([]chan WaitSignal, 0, len(subs))
	for _, ch := range subs {
		targets = append(targets, ch)
	}
	b.waitMu.RUnlock()

	for _, ch := range targets {
		select {
		case ch <- sig:
		default:
			// If a control event arrives on a full buffer, drop one stale non-control signal and enqueue.
			if sig.IsControl {
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- sig:
				default:
				}
			}
		}
	}
}

func (b *EventBroker) SubscribeEvents() (uint64, <-chan domain.WSEvent) {
	id := b.nextID.Add(1)
	ch := make(chan domain.WSEvent, 128)

	b.evMu.Lock()
	b.observers[id] = ch
	b.evMu.Unlock()

	return id, ch
}

func (b *EventBroker) UnsubscribeEvents(id uint64) {
	b.evMu.Lock()
	delete(b.observers, id)
	b.evMu.Unlock()
}

func (b *EventBroker) Broadcast(ev domain.WSEvent) {
	b.evMu.RLock()
	if len(b.observers) == 0 {
		b.evMu.RUnlock()
		return
	}
	targets := make([]chan domain.WSEvent, 0, len(b.observers))
	for _, ch := range b.observers {
		targets = append(targets, ch)
	}
	b.evMu.RUnlock()

	for _, ch := range targets {
		select {
		case ch <- ev:
		default:
		}
	}
}

// ActiveWaiterCount returns the number of currently active room waiters (useful in diagnostics/tests).
func (b *EventBroker) ActiveWaiterCount() int {
	b.waitMu.RLock()
	defer b.waitMu.RUnlock()
	total := 0
	for _, subs := range b.waiters {
		total += len(subs)
	}
	return total
}

func (b *EventBroker) SubscribeQuestion(questionID string) (uint64, <-chan struct{}) {
	id := b.nextID.Add(1)
	ch := make(chan struct{}, 4)

	b.qMu.Lock()
	if b.qWaiters[questionID] == nil {
		b.qWaiters[questionID] = make(map[uint64]chan struct{})
	}
	b.qWaiters[questionID][id] = ch
	b.qMu.Unlock()

	return id, ch
}

func (b *EventBroker) UnsubscribeQuestion(questionID string, id uint64) {
	b.qMu.Lock()
	if subs := b.qWaiters[questionID]; subs != nil {
		delete(subs, id)
		if len(subs) == 0 {
			delete(b.qWaiters, questionID)
		}
	}
	b.qMu.Unlock()
}

// NotifyQuestion wakes all agents awaiting a specific interactive questionnaire.
func (b *EventBroker) NotifyQuestion(questionID string) {
	b.qMu.RLock()
	subs := b.qWaiters[questionID]
	if len(subs) == 0 {
		b.qMu.RUnlock()
		return
	}
	targets := make([]chan struct{}, 0, len(subs))
	for _, ch := range subs {
		targets = append(targets, ch)
	}
	b.qMu.RUnlock()

	for _, ch := range targets {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
