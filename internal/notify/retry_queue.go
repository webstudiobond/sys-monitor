package notify

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const (
	channelQueueLimit    = 32
	channelRetryBase     = 5 * time.Second
	channelRetryMax      = 5 * time.Minute
	channelRetryMaxShift = 6
)

type queuedNotification struct {
	msg Message
	seq uint64
}

type channelRetryWorker struct {
	sender    Sender
	wake      chan struct{}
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

func newRetryPool(senders map[string]Sender, order []string) *retryPool {
	workers := make(map[string]*channelRetryWorker, len(order))
	for _, name := range order {
		workers[name] = &channelRetryWorker{
			sender:    senders[name],
			wake:      make(chan struct{}, 1),
			baseDelay: channelRetryBase,
		}
	}
	return &retryPool{workers: workers, order: slicesCloneOrNil(order)}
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
	item := queuedNotification{msg: msg, seq: w.nextSeq}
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
		item, ok := w.peek()
		if !ok {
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

		sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
		err := w.sender.Send(sendCtx, item.msg)
		cancel()
		if err == nil {
			w.markSent(item.seq)
			slog.Info("queued notification delivered after channel recovery", "channel", w.sender.Name())
			continue
		}
		if ctx.Err() != nil {
			return
		}
		attempts := w.markFailed()
		slog.Warn("queued notification retry failed",
			"channel", w.sender.Name(),
			"attempt", attempts,
			"error", err,
		)
	}
}

func (w *channelRetryWorker) peek() (queuedNotification, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(w.queue) == 0 {
		return queuedNotification{}, false
	}
	return w.queue[0], true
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

func (w *channelRetryWorker) markSent(seq uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.attempts = 0
	if len(w.queue) > 0 && w.queue[0].seq == seq {
		w.queue[0] = queuedNotification{}
		w.queue = w.queue[1:]
		if len(w.queue) == 0 {
			w.queue = nil
		}
	}
}

func (w *channelRetryWorker) markFailed() int {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.attempts++
	return w.attempts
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
