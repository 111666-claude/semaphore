package tasks

import (
	"time"

	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/util"
	log "github.com/sirupsen/logrus"
)

// taskMaxDuration returns the configured maximum wall-clock duration of a
// synchronous (local) task run. A non-positive value disables the deadline.
// The config knob is shared with the remote-runner dispatch timeout
// (RemoteJob.scheduleTimeout) and the task survey-secret lifetime.
func (p *TaskPool) taskMaxDuration() time.Duration {
	return util.Config.TaskMaxDuration()
}

// armMaxDurationTimeout starts the per-run deadline when
// util.Config.MaxTaskDurationSec is positive. The returned stop function
// disarms the timer; it is safe to call more than once and is invoked both
// when Job.Run returns and by the run() defer for early exits.
//
// The callback never settles the task itself: it records that the deadline won
// the race and requests cancellation through the same Kill path as a user
// stop. The run goroutine then observes the cancelled job, lets the executor
// reap its child processes, and performs the single terminal settlement in
// run()/finishRun. This keeps "timeout callback settles once" structural
// rather than relying on a lock around a second settlement path.
func (t *TaskRunner) armMaxDurationTimeout() func() {
	if t.pool == nil {
		return func() {}
	}

	d := t.pool.taskMaxDuration()
	if d <= 0 {
		return func() {}
	}

	timer := time.AfterFunc(d, func() {
		t.onMaxDurationTimeout(d)
	})

	return func() {
		timer.Stop()
	}
}

// onMaxDurationTimeout is the deadline callback. It is idempotent: the
// timeoutFired CAS ensures a duplicated/invoked callback (and the timer's
// own single fire) requests cancellation at most once.
func (t *TaskRunner) onMaxDurationTimeout(d time.Duration) {
	if !t.timeoutFired.CompareAndSwap(false, true) {
		return
	}

	log.WithFields(log.Fields{
		"task_id":          t.Task.ID,
		"context":          "task_timeout",
		"max_duration_sec": int(d.Seconds()),
	}).Warn("Task exceeded the maximum execution time; cancelling the run")

	t.endReason.Store(audit.EndReasonTimeout)

	t.Logf("Task exceeded the maximum execution time of %s. Cancelling the run.", d.Round(time.Second))

	// Kill propagates cancellation to the executor's StopCh; for the local
	// executor that signals the child process group (SIGTERM, grace, SIGKILL)
	// and waitCommand reaps it before Job.Run returns.
	t.kill()
}
