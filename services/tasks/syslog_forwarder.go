package tasks

import (
	"time"

	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/pkg/tz"
	"github.com/semaphoreui/semaphore/services/syslogforward"
)

// SyslogForwarder is the task-facing seam of the per-project syslog
// forwarding service. The concrete implementation lives in
// services/syslogforward; declaring the interface here keeps the pool
// decoupled and lets tests inject a fake. A nil forwarder (the open-source
// default before wiring) disables forwarding without touching any other path.
type SyslogForwarder interface {
	ForwardOutput(task syslogforward.TaskIdentity, line string, at time.Time)
	ForwardTerminal(task syslogforward.TaskIdentity, status task_logger.TaskStatus, at time.Time)
}

// syslogIdentity builds the immutable label set forwarded with every message
// of a task. It deliberately excludes task parameters, survey answers and
// credentials: only the identity the SIEM needs to correlate the stream.
func (t *TaskRunner) syslogIdentity() syslogforward.TaskIdentity {
	return syslogforward.TaskIdentity{
		ID:           t.Task.ID,
		ProjectID:    t.Task.ProjectID,
		TemplateID:   t.Task.TemplateID,
		TemplateName: t.Template.Name,
		Username:     t.Username,
		Alias:        t.Alias,
	}
}

// forwardOutput sends one persisted log record to the project's syslog
// targets, if any. It is called after the record was accepted for the
// database, so forwarding can never influence task execution.
func (p *TaskPool) forwardOutput(t *TaskRunner, line string, at time.Time) {
	if p.syslogForwarder == nil {
		return
	}
	p.syslogForwarder.ForwardOutput(t.syslogIdentity(), line, at)
}

// forwardTerminal sends the single final event. It is called from the one
// completion point shared by local and remote tasks, so the terminal event is
// emitted exactly once even when status updates race.
func (p *TaskPool) forwardTerminal(t *TaskRunner) {
	if p.syslogForwarder == nil {
		return
	}
	p.syslogForwarder.ForwardTerminal(t.syslogIdentity(), t.Task.Status, tz.Now())
}
