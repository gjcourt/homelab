package bridge

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrQueueTimeout means a turn waited longer than the queue timeout.
var ErrQueueTimeout = errors.New("queue timeout")

// limiter caps running turns across all chats, first come first served.
type limiter struct {
	mu      sync.Mutex
	max     int
	running int
	waiters []*waiter
	changed chan struct{} // closed and replaced whenever the queue moves
}

type waiter struct {
	ready   chan struct{}
	granted bool
}

func newLimiter(max int) *limiter {
	return &limiter{max: max, changed: make(chan struct{})}
}

func (l *limiter) notifyLocked() {
	close(l.changed)
	l.changed = make(chan struct{})
}

// counts returns running and queued turns.
func (l *limiter) counts() (running, queued int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running, len(l.waiters)
}

// acquire takes a turn slot. While it waits it calls queued with the number
// of turns ahead of this one, whenever that changes. It gives up after
// timeout (ErrQueueTimeout) or when ctx ends.
func (l *limiter) acquire(ctx context.Context, timeout time.Duration, queued func(ahead int)) error {
	l.mu.Lock()
	if l.running < l.max && len(l.waiters) == 0 {
		l.running++
		l.mu.Unlock()
		return nil
	}
	w := &waiter{ready: make(chan struct{})}
	l.waiters = append(l.waiters, w)
	l.notifyLocked()
	l.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	last := -1
	for {
		l.mu.Lock()
		ahead := -1
		for i, x := range l.waiters {
			if x == w {
				ahead = i
			}
		}
		changed := l.changed
		l.mu.Unlock()
		if ahead >= 0 && ahead != last {
			queued(ahead)
			last = ahead
		}
		select {
		case <-w.ready:
			return nil
		case <-changed:
		case <-timer.C:
			return l.abandon(w, ErrQueueTimeout)
		case <-ctx.Done():
			return l.abandon(w, ctx.Err())
		}
	}
}

// abandon removes w from the queue. If the slot was granted in the meantime
// it is handed on, so it is never lost.
func (l *limiter) abandon(w *waiter, err error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w.granted {
		l.releaseLocked()
		return err
	}
	for i, x := range l.waiters {
		if x == w {
			l.waiters = append(l.waiters[:i], l.waiters[i+1:]...)
			break
		}
	}
	l.notifyLocked()
	return err
}

func (l *limiter) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.releaseLocked()
}

func (l *limiter) releaseLocked() {
	if len(l.waiters) > 0 {
		w := l.waiters[0]
		l.waiters = l.waiters[1:]
		w.granted = true
		close(w.ready)
	} else {
		l.running--
	}
	l.notifyLocked()
}

// Lock holders, so a refused message can say why.
const (
	lockTurn    = "turn"
	lockCleanup = "cleanup"
)

// chatLocks allows one turn per chat. A held lock covers the queue wait too,
// so a second message to a queued chat is refused rather than queued twice.
// TTL cleanup takes the same lock.
type chatLocks struct {
	mu   sync.Mutex
	held map[string]string
}

// tryLock takes key for holder, or reports who holds it.
func (c *chatLocks) tryLock(key, holder string) (bool, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held == nil {
		c.held = map[string]string{}
	}
	if h, ok := c.held[key]; ok {
		return false, h
	}
	c.held[key] = holder
	return true, ""
}

func (c *chatLocks) unlock(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.held, key)
}
