// Track local creates so a delete can interrupt them before taking the mutation lock.
package substrateadapter

import (
	"context"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type createTracker struct {
	mu   sync.Mutex
	byID map[string]*pendingCalls
}

type pendingCalls struct {
	creates map[context.Context]context.CancelFunc
	deletes int
}

// Register before waiting for the mutation lock. A queued retry must not
// recreate a sandbox after a successful delete.
func (tracker *createTracker) beginCreate(ctx context.Context, id string) (context.Context, func(), error) {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	calls := tracker.calls(id)
	if calls.deletes > 0 {
		return nil, nil, status.Error(codes.Canceled, "sandbox deletion in progress")
	}
	ctx, cancel := context.WithCancel(ctx)
	calls.creates[ctx] = cancel
	return ctx, func() {
		cancel()
		tracker.mu.Lock()
		defer tracker.mu.Unlock()
		delete(calls.creates, ctx)
		tracker.removeIfIdle(id, calls)
	}, nil
}

func (tracker *createTracker) beginDelete(id string) func() {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	calls := tracker.calls(id)
	calls.deletes++
	for _, cancel := range calls.creates {
		cancel()
	}
	return func() {
		tracker.mu.Lock()
		defer tracker.mu.Unlock()
		calls.deletes--
		tracker.removeIfIdle(id, calls)
	}
}

func (tracker *createTracker) calls(id string) *pendingCalls {
	if tracker.byID == nil {
		tracker.byID = make(map[string]*pendingCalls)
	}
	if tracker.byID[id] == nil {
		tracker.byID[id] = &pendingCalls{creates: make(map[context.Context]context.CancelFunc)}
	}
	return tracker.byID[id]
}

func (tracker *createTracker) removeIfIdle(id string, calls *pendingCalls) {
	if len(calls.creates) == 0 && calls.deletes == 0 {
		delete(tracker.byID, id)
	}
}
