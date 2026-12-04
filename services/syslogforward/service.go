package syslogforward

import (
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	log "github.com/sirupsen/logrus"
)

// Config holds the tunables of the forwarding service. Zero values fall back
// to the defaults in NewService.
type Config struct {
	// RefreshInterval is how often the enabled targets are re-read from the
	// database, so a target created or changed in the API starts or changes
	// forwarding without a restart.
	RefreshInterval time.Duration
}

// defaultRefreshInterval bounds how stale a target change can be.
const defaultRefreshInterval = 10 * time.Second

// terminalTombstoneRetention bounds how long a "terminal already sent" marker
// is kept after the task finishes. Duplicate completions arrive within the
// finalization of one task; the window only has to cover that race, and a
// short bound keeps the map from growing across long-lived processes.
const terminalTombstoneRetention = 5 * time.Minute

// Service fans task output out to the enabled syslog targets of each project.
// It is safe for concurrent use: the task pipeline calls its methods from
// several goroutines. Every worker is independent, so an unreachable receiver
// can neither block another project nor the global audit syslog stream.
type Service struct {
	store          Store
	secretProvider SecretProvider
	metrics        Metrics
	cfg            Config
	hostname       string

	mu      sync.RWMutex
	workers map[int]*targetWorker // key: target ID
	// projectTargets maps a project to the IDs of its currently enabled targets.
	projectTargets map[int][]int

	// seq gives every task a monotonically increasing per-task sequence
	// number, shared across all of its targets, so the receiver can reorder
	// frames even when they arrive out of order.
	seqMu sync.Mutex
	seq   map[int]int64 // key: task ID

	// terminalSent records, for every task that already produced a terminal
	// event, which targets received it. The entry is kept for a bounded
	// retention window so a racing duplicate completion can not emit a second
	// terminal event, then removed by a timer.
	terminalMu   sync.Mutex
	terminalSent map[int]map[int]struct{} // key: task ID -> target ID set
	terminalAt   map[int]time.Time

	redactors *redactorCache

	stop    chan struct{}
	stopped chan struct{}
	started atomic.Bool
}

// NewService builds the forwarding service. The service does no work until
// Start is called; a nil secretProvider simply disables value masking while
// keeping the URL-credential backstop.
func NewService(store Store, secretProvider SecretProvider, metrics Metrics, cfg Config) *Service {
	if cfg.RefreshInterval <= 0 {
		cfg.RefreshInterval = defaultRefreshInterval
	}
	hostname, _ := os.Hostname()
	return &Service{
		store:          store,
		secretProvider: secretProvider,
		metrics:        metrics,
		cfg:            cfg,
		hostname:       hostname,
		workers:        make(map[int]*targetWorker),
		projectTargets: make(map[int][]int),
		seq:            make(map[int]int64),
		terminalSent:   make(map[int]map[int]struct{}),
		terminalAt:     make(map[int]time.Time),
		redactors:      newRedactorCache(),
		stop:           make(chan struct{}),
		stopped:        make(chan struct{}),
	}
}

// Start launches the target refresh loop. It is idempotent.
func (s *Service) Start() {
	if !s.started.CompareAndSwap(false, true) {
		return
	}
	// Load the targets immediately so the first task after a restart forwards.
	if err := s.refreshTargets(); err != nil {
		log.WithError(err).WithField("context", "syslog_forward").
			Error("initial syslog target refresh failed")
	}
	go s.refreshLoop()
}

// Stop terminates every worker and waits for their queues to drain.
func (s *Service) Stop() {
	if !s.started.CompareAndSwap(true, false) {
		return
	}
	close(s.stop)
	<-s.stopped
}

func (s *Service) refreshLoop() {
	defer close(s.stopped)
	ticker := time.NewTicker(s.cfg.RefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := s.refreshTargets(); err != nil {
				log.WithError(err).WithField("context", "syslog_forward").
					Warn("syslog target refresh failed; keeping the previous workers")
			}
			s.reapTerminalTombstones()
		case <-s.stop:
			s.mu.RLock()
			workers := make([]*targetWorker, 0, len(s.workers))
			for _, w := range s.workers {
				workers = append(workers, w)
			}
			s.mu.RUnlock()
			for _, w := range workers {
				close(w.stop)
				<-w.stopped
			}
			return
		}
	}
}

// refreshTargets reconciles the running workers with the enabled targets in
// the database. New targets start a worker; removed or disabled targets stop
// theirs; changed targets are replaced so new limits or addresses take effect.
// A refresh error leaves the previous workers running.
func (s *Service) refreshTargets() error {
	projects, err := s.projectsWithTargets()
	if err != nil {
		return err
	}

	want := make(map[int]db.ProjectSyslogTarget)
	projectMap := make(map[int][]int)
	for projectID, targets := range projects {
		for _, target := range targets {
			want[target.ID] = target
			projectMap[projectID] = append(projectMap[projectID], target.ID)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Stop workers that disappeared, were disabled, or changed.
	for id, worker := range s.workers {
		target, ok := want[id]
		if !ok || !targetsEqual(worker.target, target) {
			close(worker.stop)
			<-worker.stopped
			delete(s.workers, id)
		}
	}

	// Start workers for new targets.
	for id, target := range want {
		if _, ok := s.workers[id]; ok {
			continue
		}
		worker := newTargetWorker(target, s.metrics, s.hostname)
		go worker.run()
		s.workers[id] = worker
	}

	s.projectTargets = projectMap
	return nil
}

// projectsWithTargets groups every enabled target by project.
func (s *Service) projectsWithTargets() (map[int][]db.ProjectSyslogTarget, error) {
	return s.allEnabledTargets()
}

func (s *Service) allEnabledTargets() (map[int][]db.ProjectSyslogTarget, error) {
	all, err := s.store.GetAllEnabledSyslogTargets()
	if err != nil {
		return nil, err
	}
	grouped := make(map[int][]db.ProjectSyslogTarget)
	for i := range all {
		target := all[i]
		grouped[target.ProjectID] = append(grouped[target.ProjectID], target)
	}
	return grouped, nil
}

// ForwardOutput sends one output line of a task to every enabled target of
// its project. It never blocks on a slow receiver (see targetWorker.enqueue)
// and masks the task's secrets before anything is serialized.
func (s *Service) ForwardOutput(task TaskIdentity, line string, at time.Time) {
	targets := s.targetsFor(task.ProjectID)
	if len(targets) == 0 {
		return
	}

	masked := s.maskLine(task.ProjectID, task.ID, line)

	// One sequence number per event, shared by every target, so the receiver
	// sees identical ordering regardless of how many targets the project has.
	seq := s.nextSeq(task.ID)
	for _, worker := range targets {
		worker.enqueue(Event{
			Kind:         EventKindOutput,
			ProjectID:    task.ProjectID,
			TaskID:       task.ID,
			TemplateID:   task.TemplateID,
			TemplateName: task.TemplateName,
			Username:     task.Username,
			Alias:        task.Alias,
			Seq:          seq,
			Time:         at,
			Output:       masked,
		})
	}
}

// ForwardTerminal sends the single final event of a task. The event is queued
// at most once per target even if the task reaches a terminal status twice;
// afterwards the task's sequence counter, secret redactor and terminal
// bookkeeping are released.
func (s *Service) ForwardTerminal(task TaskIdentity, status task_logger.TaskStatus, at time.Time) {
	targets := s.targetsFor(task.ProjectID)
	if len(targets) == 0 {
		s.releaseTaskSecrets(task.ID)
		return
	}

	// One sequence number for the terminal event across every target.
	seq := s.nextSeq(task.ID)
	for _, worker := range targets {
		if !s.markTerminalSent(task.ID, worker.target.ID) {
			continue
		}
		worker.enqueue(Event{
			Kind:         EventKindTerminal,
			ProjectID:    task.ProjectID,
			TaskID:       task.ID,
			TemplateID:   task.TemplateID,
			TemplateName: task.TemplateName,
			Username:     task.Username,
			Alias:        task.Alias,
			Seq:          seq,
			Time:         at,
			Status:       string(status),
			Output:       "",
		})
	}

	// Drop the secret material and sequence counter now, but keep the
	// terminal tombstone for a bounded retention window so a racing duplicate
	// completion can not emit a second terminal event. The refresh loop
	// reaps expired tombstones, so no per-task goroutine is created.
	s.releaseTaskSecrets(task.ID)
}

// TestTarget dials a target once and returns the dial error, backing the API's
// "test connection" action. It does not start a worker.
func (s *Service) TestTarget(target db.ProjectSyslogTarget) error {
	target.Normalize()
	conn, err := newDialer().dial(target)
	if err != nil {
		return err
	}
	return conn.Close()
}

func (s *Service) targetsFor(projectID int) []*targetWorker {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := s.projectTargets[projectID]
	workers := make([]*targetWorker, 0, len(ids))
	for _, id := range ids {
		if worker, ok := s.workers[id]; ok {
			workers = append(workers, worker)
		}
	}
	return workers
}

func (s *Service) nextSeq(taskID int) int64 {
	s.seqMu.Lock()
	defer s.seqMu.Unlock()
	s.seq[taskID]++
	return s.seq[taskID]
}

func (s *Service) markTerminalSent(taskID int, targetID int) bool {
	s.terminalMu.Lock()
	defer s.terminalMu.Unlock()
	if s.terminalSent[taskID] == nil {
		s.terminalSent[taskID] = make(map[int]struct{})
	}
	if _, ok := s.terminalSent[taskID][targetID]; ok {
		return false
	}
	s.terminalSent[taskID][targetID] = struct{}{}
	if _, ok := s.terminalAt[taskID]; !ok {
		s.terminalAt[taskID] = time.Now()
	}
	return true
}

// releaseTaskSecrets drops the task's sequence counter and redactor. The
// terminal tombstone is deliberately kept (see scheduleTombstoneExpiry).
func (s *Service) releaseTaskSecrets(taskID int) {
	s.seqMu.Lock()
	delete(s.seq, taskID)
	s.seqMu.Unlock()
	s.redactors.delete(taskID)
}

// reapTerminalTombstones removes terminal markers older than the retention
// window. It runs on the refresh ticker, so the tombstone map stays bounded
// for the lifetime of a long-running process without a per-task timer.
func (s *Service) reapTerminalTombstones() {
	now := time.Now()
	s.terminalMu.Lock()
	defer s.terminalMu.Unlock()
	for taskID, at := range s.terminalAt {
		if now.Sub(at) >= terminalTombstoneRetention {
			delete(s.terminalSent, taskID)
			delete(s.terminalAt, taskID)
		}
	}
}

// maskLine loads the task's secrets on first use and applies the redactor.
// Lookup failures are logged once per task (the redactor then stays empty)
// and never stop the line: the URL-credential backstop still runs.
func (s *Service) maskLine(projectID int, taskID int, line string) string {
	if r := s.redactors.get(taskID); r != nil {
		return r.mask(line)
	}

	var values []string
	if s.secretProvider != nil {
		var err error
		values, err = s.secretProvider.TaskSecretValues(projectID, taskID)
		if err != nil {
			log.WithError(err).WithFields(log.Fields{
				"context":    "syslog_forward",
				"task_id":    taskID,
				"project_id": projectID,
			}).Warn("could not load task secrets for syslog masking")
			values = nil
		}
	}
	r := newRedactor(values)
	s.redactors.set(taskID, r)
	return r.mask(line)
}

// targetsEqual reports whether a running worker must be replaced for a
// configuration change. Identity (the primary key) is compared by the caller.
func targetsEqual(a, b db.ProjectSyslogTarget) bool {
	return a.ProjectID == b.ProjectID &&
		a.Name == b.Name &&
		a.Enabled == b.Enabled &&
		a.Network == b.Network &&
		a.Address == b.Address &&
		optionalEqual(a.Tag, b.Tag) &&
		optionalEqual(a.CAFile, b.CAFile) &&
		optionalEqual(a.ServerName, b.ServerName) &&
		a.MaxLineBytes == b.MaxLineBytes &&
		a.MaxQueueEvents == b.MaxQueueEvents &&
		a.Timeout == b.Timeout &&
		a.RetryAttempts == b.RetryAttempts
}

func optionalEqual(a, b *string) bool {
	return optionalString(a) == optionalString(b)
}

func optionalString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
