package runner

import (
	"sync"

	"github.com/ketki-mude/processlens/internal/store"
)

// Progress is one update about a discovery run, sent to SSE clients.
type Progress struct {
	RunID   int64           `json:"run_id"`
	Status  store.RunStatus `json:"status"`
	Stage   string          `json:"stage"`   // what is happening, e.g. "loading events"
	Percent int             `json:"percent"` // rough progress, 0–100
	Error   string          `json:"error,omitempty"`
}

// subscriberBuffer is how many updates a slow subscriber can fall behind
// before further updates to it are dropped.
const subscriberBuffer = 16

// Broker passes progress updates from runs to the clients watching them.
// It lives in this process only: with several API instances, a client must
// reach the instance running its discovery (Redis pub/sub could lift this).
type Broker struct {
	mu   sync.Mutex
	subs map[int64]map[chan Progress]struct{} // run ID → subscriber channels
}

// NewBroker returns an empty Broker.
func NewBroker() *Broker {
	return &Broker{subs: make(map[int64]map[chan Progress]struct{})}
}

// Subscribe returns a channel of updates for one run and a function that
// ends the subscription. The channel is closed after the run's final update
// (succeeded or failed) or when unsubscribe is called.
func (b *Broker) Subscribe(runID int64) (updates <-chan Progress, unsubscribe func()) {
	ch := make(chan Progress, subscriberBuffer)

	b.mu.Lock()
	if b.subs[runID] == nil {
		b.subs[runID] = make(map[chan Progress]struct{})
	}
	b.subs[runID][ch] = struct{}{}
	b.mu.Unlock()

	unsubscribe = func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		// The channel may already be closed by a final Publish; only close
		// it if it is still registered, so it is never closed twice.
		if _, ok := b.subs[runID][ch]; ok {
			delete(b.subs[runID], ch)
			close(ch)
		}
	}
	return ch, unsubscribe
}

// Publish sends p to everyone watching its run. It never blocks: a
// subscriber whose buffer is full misses this update. After a final update
// all of the run's channels are closed, so no subscriber waits forever; a
// subscriber that missed the final update reads the final state elsewhere
// (the SSE handler re-reads it from the database).
func (b *Broker) Publish(p Progress) {
	b.mu.Lock()
	defer b.mu.Unlock()

	for ch := range b.subs[p.RunID] {
		select {
		case ch <- p:
		default: // subscriber is too slow; skip this update for it
		}
	}

	if p.Status.Done() {
		for ch := range b.subs[p.RunID] {
			close(ch)
		}
		delete(b.subs, p.RunID)
	}
}
