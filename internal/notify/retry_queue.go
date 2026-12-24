package notify

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

const (
	channelQueueLimit    = 32
	channelRetryBase     = 5 * time.Second
	channelRetryMax      = 5 * time.Minute
	channelRetryMaxShift = 6
	channelRetryLifetime = time.Hour
)

type queuedNotification struct {
	queuedAt time.Time
	msg      Message
	seq      uint64
}

type channelRetryWorker struct {
	sender    Sender
	wake      chan struct{}
	now       func() time.Time
	queue     []queuedNotification
	baseDelay time.Duration
	nextSeq   uint64
	attempts  int
	mu        sync.Mutex
}

type retryPool struct {
	workers map[string]*channelRetryWorker
	order   []string
}

func newRetryPool(senders map[string]Sender, order []string, now func() time.Time) *retryPool {
	workers := make(map[string]*channelRetryWorker, len(order))
	for _, name := range order {
		workers[name] = newRetryWorker(senders[name], now)
	}
	return &retryPool{workers: workers, order: slicesCloneOrNil(order)}
}

func newRetryWorker(sender Sender, now func() time.Time) *channelRetryWorker {
	if now == nil {
		now = time.Now
	}
	return &channelRetryWorker{
		sender:    sender,
		wake:      make(chan struct{}, 1),
		now:       now,
		baseDelay: channelRetryBase,
	}
}

func slicesCloneOrNil(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, len(items))
	copy(out, items)
	return out
}

func (p *retryPool) enqueue(channel string, msg Message) {
	worker, ok := p.workers[channel]
	if !ok {
		return
	}
	worker.enqueue(msg)
}

func (p *retryPool) run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, name := range p.order {
		worker := p.workers[name]
		wg.Go(func() {
			worker.run(ctx)
		})
	}
	wg.Wait()
}

func (w *channelRetryWorker) enqueue(msg Message) {
	w.mu.Lock()
	w.nextSeq++
	item := queuedNotification{msg: msg, queuedAt: w.now(), seq: w.nextSeq}
	if len(w.queue) >= channelQueueLimit {
		slog.Warn("channel retry queue full, dropping oldest notification",
			"channel", w.sender.Name(),
			"limit", channelQueueLimit,
		)
		copy(w.queue, w.queue[1:])
		w.queue[len(w.queue)-1] = item
	} else {
		w.queue = append(w.queue, item)
	}
	w.mu.Unlock()

	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *channelRetryWorker) run(ctx context.Context) {
	for {
		if w.idle() {
			select {
			case <-ctx.Done():
				return
			case <-w.wake:
				continue
			}
		}

		if !waitRetryContext(ctx, w.retryDelay()) {
			return
		}
		if dropped := w.dropExpired(w.now()); dropped > 0 {
			slog.Warn("queued notifications expired before the channel recovered",
				"channel", w.sender.Name(),
				"dropped", dropped,
			)
		}
		item, ok := w.peek()
		if !ok {
			continue
		}

		sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
		err := w.sender.Send(sendCtx, item.msg)
		cancel()
		switch {
		case err == nil:
			w.settle(item.seq)
			slog.Info("queued notification delivered after channel recovery", "channel", w.sender.Name())
		case ctx.Err() != nil:
			return
		case !errors.Is(err, errRetryable):
			slog.Warn("queued notification rejected by the channel, dropping it",
				"channel", w.sender.Name(),
				"error", err,
			)
			w.settle(item.seq)
		default:
			attempts := w.markFailed()
			slog.Warn("queued notification retry failed",
				"channel", w.sender.Name(),
				"attempt", attempts,
				"error", err,
			)
		}
	}
}

func (w *channelRetryWorker) idle() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	return len(w.queue) == 0
}

func (w *channelRetryWorker) peek() (queuedNotification, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(w.queue) == 0 {
		return queuedNotification{}, false
	}
	return w.queue[0], true
}

func (w *channelRetryWorker) dropExpired(now time.Time) int {
	w.mu.Lock()
	defer w.mu.Unlock()

	dropped := 0
	for len(w.queue) > 0 && now.Sub(w.queue[0].queuedAt) >= channelRetryLifetime {
		dropped++
		w.take(w.queue[0].seq)
	}
	if dropped > 0 && len(w.queue) == 0 {
		w.attempts = 0
	}
	return dropped
}

func (w *channelRetryWorker) retryDelay() time.Duration {
	w.mu.Lock()
	attempts := w.attempts
	base := w.baseDelay
	w.mu.Unlock()

	if base <= 0 {
		return 0
	}
	delay := base
	for range min(attempts, channelRetryMaxShift) {
		if delay > channelRetryMax/2 {
			return channelRetryMax
		}
		delay *= 2
	}
	return min(delay, channelRetryMax)
}

func (w *channelRetryWorker) settle(seq uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.attempts = 0
	w.take(seq)
}

func (w *channelRetryWorker) markFailed() int {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.attempts++
	return w.attempts
}

func (w *channelRetryWorker) take(seq uint64) {
	if len(w.queue) == 0 || w.queue[0].seq != seq {
		return
	}
	w.queue[0] = queuedNotification{}
	w.queue = w.queue[1:]
	if len(w.queue) == 0 {
		w.queue = nil
	}
}

func waitRetryContext(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
