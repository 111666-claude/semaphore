package syslogforward

import (
	"net"
	"time"

	"github.com/semaphoreui/semaphore/db"
	log "github.com/sirupsen/logrus"
)

// dropReason names the point at which an event had to be discarded.
const (
	dropQueueFull      = "queue_full"
	dropRetriesExhaust = "retries_exhausted"
)

// flushInterval is how long a worker holds a partial batch before sending it.
// It bounds the delay of an output line under a quiet task without waiting for
// the queue to fill.
const flushInterval = 500 * time.Millisecond

// maxBatch caps one write so a single syslog frame stays well below common
// receiver message limits even when the queue drains a backlog.
const maxBatch = 100

// targetWorker owns the FIFO of exactly one syslog target. One worker per
// target means a slow or unreachable receiver blocks only its own queue:
// another project's target keeps sending, and the global audit stream is on
// a separate component entirely.
type targetWorker struct {
	target  db.ProjectSyslogTarget
	queue   chan Event
	stop    chan struct{}
	stopped chan struct{}

	dialer   *dialer
	metrics  Metrics
	hostname string
	logger   *log.Entry
}

func newTargetWorker(target db.ProjectSyslogTarget, metrics Metrics, hostname string) *targetWorker {
	return &targetWorker{
		target:   target,
		queue:    make(chan Event, target.MaxQueueEvents),
		stop:     make(chan struct{}),
		stopped:  make(chan struct{}),
		dialer:   newDialer(),
		metrics:  metrics,
		hostname: hostname,
		logger: log.WithFields(log.Fields{
			"context":          "syslog_forward",
			"syslog_target_id": target.ID,
			"syslog_target":    target.Name,
			"project_id":       target.ProjectID,
		}),
	}
}

// enqueue adds an event without blocking the task pipeline. When the bounded
// queue is full the oldest queued event is dropped (head-drop), because a
// live task must not be stalled by a receiver outage and the newest lines are
// the most useful. The terminal event gets one bounded wait for a slot before
// the same head-drop rule applies, so it is preferred over output but can not
// block forever either.
func (w *targetWorker) enqueue(e Event) bool {
	select {
	case w.queue <- e:
		return true
	default:
	}

	if e.Kind == EventKindTerminal {
		// A short bounded wait for the terminal event only. Output keeps its
		// non-blocking contract; the final status gets one chance to queue.
		timer := time.NewTimer(w.target.DialTimeout())
		defer timer.Stop()
		select {
		case w.queue <- e:
			return true
		case <-timer.C:
		case <-w.stop:
		}
	}

	select {
	case <-w.queue:
		w.metrics.IncEventsDropped(w.target.ID, w.target.Network, dropQueueFull)
		w.logger.Warn("syslog target queue full; dropped the oldest event")
	default:
	}
	select {
	case w.queue <- e:
		return true
	default:
		w.metrics.IncEventsDropped(w.target.ID, w.target.Network, dropQueueFull)
		return false
	}
}

func (w *targetWorker) run() {
	defer close(w.stopped)

	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()

	batch := make([]Event, 0, maxBatch)

	flush := func() {
		if len(batch) == 0 {
			return
		}
		w.sendWithRetry(batch)
		batch = batch[:0]
	}

	for {
		select {
		case e := <-w.queue:
			batch = append(batch, e)
			// Drain everything already queued so a backlog clears in batches
			// rather than one event per tick.
			draining := true
			for draining && len(batch) < maxBatch {
				select {
				case next := <-w.queue:
					batch = append(batch, next)
				default:
					draining = false
				}
			}
			if len(batch) >= maxBatch {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-w.stop:
			// Drain whatever is still buffered so a graceful shutdown does
			// not lose the terminal events already accepted.
			for {
				select {
				case e := <-w.queue:
					batch = append(batch, e)
					if len(batch) >= maxBatch {
						flush()
						batch = batch[:0]
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

// sendWithRetry opens a fresh connection and writes the batch. On failure it
// retries the whole batch up to the configured attempts with exponential
// backoff; the batch is the unit of retry, so ordering is preserved. When the
// attempts are exhausted the batch is dropped head-first with a counter, and
// the worker moves on rather than blocking the queue forever.
func (w *targetWorker) sendWithRetry(batch []Event) {
	var lastErr error

	for attempt := 0; attempt < w.target.RetryAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(retryBackoff(attempt-1, time.Second)):
			case <-w.stop:
				w.countDrops(batch, dropRetriesExhaust)
				return
			}
		}

		if err := w.sendOnce(batch); err != nil {
			lastErr = err
			w.metrics.IncSendFailures(w.target.ID, w.target.Network)
			w.logger.WithError(err).WithField("attempt", attempt+1).
				Warn("syslog target send failed; will retry within the bounded policy")
			continue
		}

		for range batch {
			w.metrics.IncEventsSent(w.target.ID, w.target.Network)
		}
		return
	}

	w.logger.WithError(lastErr).Errorf(
		"syslog target unreachable after %d attempts; dropping %d event(s)",
		w.target.RetryAttempts, len(batch))
	w.countDrops(batch, dropRetriesExhaust)
}

func (w *targetWorker) countDrops(batch []Event, reason string) {
	for range batch {
		w.metrics.IncEventsDropped(w.target.ID, w.target.Network, reason)
	}
}

// sendOnce dials, writes every frame with a write deadline, and closes.
func (w *targetWorker) sendOnce(batch []Event) error {
	conn, err := w.dialer.dial(w.target)
	if err != nil {
		w.metrics.IncConnections(w.target.ID, w.target.Network, false)
		return err
	}
	w.metrics.IncConnections(w.target.ID, w.target.Network, true)
	defer closeConn(conn)

	timeout := w.target.DialTimeout()
	for _, e := range batch {
		frame := formatRFC5424(e, w.target.EffectiveTag(), w.hostname, w.target.MaxLineBytes)
		if err := conn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
			return err
		}
		if _, err := conn.Write([]byte(frame + "\n")); err != nil {
			return err
		}
	}
	return nil
}

func closeConn(conn net.Conn) {
	_ = conn.Close()
}
