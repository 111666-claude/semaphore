package schedules

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/semaphoreui/semaphore/pkg/common_errors"
	"github.com/semaphoreui/semaphore/pro_interfaces"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/services/server"
	"github.com/semaphoreui/semaphore/util"

	"github.com/robfig/cron/v3"
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db_lib"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/services/tasks"
	log "github.com/sirupsen/logrus"
)

type ScheduleRunner struct {
	projectID         int
	scheduleID        int
	pool              *SchedulePool
	encryptionService server.AccessKeyEncryptionService
	keyInstaller      db_lib.AccessKeyInstaller
}

type oneTimeSchedule struct {
	runAt time.Time
	ran   bool
}

func (s *oneTimeSchedule) Next(t time.Time) time.Time {
	if s.ran {
		return time.Time{}
	}

	if !t.Before(s.runAt) {
		s.ran = true
		return time.Time{}
	}

	return s.runAt
}

func CreateScheduleRunner(
	projectID int,
	scheduleID int,
	pool *SchedulePool,
	encryptionService server.AccessKeyEncryptionService,
	keyInstaller db_lib.AccessKeyInstaller,
) ScheduleRunner {
	return ScheduleRunner{
		projectID:         projectID,
		scheduleID:        scheduleID,
		pool:              pool,
		encryptionService: encryptionService,
		keyInstaller:      keyInstaller,
	}
}

func (r ScheduleRunner) tryUpdateScheduleCommitHash(schedule db.Schedule) (updated bool, err error) {
	repo, err := r.pool.store.GetRepository(schedule.ProjectID, *schedule.RepositoryID)
	if err != nil {
		return
	}

	err = r.pool.encryptionService.DeserializeSecret(&repo.SSHKey)
	if err != nil {
		return
	}

	// The project may map this host to another credential, the same as it would
	// for a task.
	hostConfigs, err := db_lib.InstallProjectHostConfigs(
		r.pool.store, r.pool.encryptionService, schedule.ProjectID, task_logger.NopLogger{})
	if err != nil {
		return
	}
	defer hostConfigs.Destroy()

	// Only a template schedule can be a commit checker (Schedule.Validate);
	// the template id names the working copy of the repository.
	templateID := 0
	if schedule.TemplateID != nil {
		templateID = *schedule.TemplateID
	}

	remoteHash, err := db_lib.GitRepository{
		Logger:      nil,
		TemplateID:  templateID,
		Repository:  repo,
		Client:      db_lib.CreateDefaultGitClient(r.keyInstaller),
		HostConfigs: hostConfigs,
	}.GetLastRemoteCommitHash()

	if err != nil {
		return
	}

	if schedule.LastCommitHash != nil && remoteHash == *schedule.LastCommitHash {
		return
	}

	err = r.pool.store.SetScheduleCommitHash(schedule.ProjectID, schedule.ID, remoteHash)
	if err != nil {
		return
	}

	updated = true
	return
}

func (r ScheduleRunner) Run() {
	schedule, err := r.pool.store.GetSchedule(r.projectID, r.scheduleID)
	if err != nil {
		log.WithError(err).WithFields(log.Fields{
			"context":     common_errors.GetErrorContext(),
			"project_id":  r.projectID,
			"schedule_id": r.scheduleID,
		}).Error("failed to get schedule")
		return
	}

	scheduleType := schedule.Type
	if scheduleType == "" {
		scheduleType = db.ScheduleTypeCron
	}

	if schedule.RepositoryID != nil {
		var updated bool
		updated, err = r.tryUpdateScheduleCommitHash(schedule)
		if err != nil {
			log.WithError(err).WithFields(log.Fields{
				"context":     common_errors.GetErrorContext(),
				"project_id":  r.projectID,
				"schedule_id": r.scheduleID,
			}).Error("failed to update schedule commit hash")
			return
		}
		if !updated {
			return
		}
	}

	// In HA mode, ensure only one node fires this schedule occurrence.
	if r.pool.dedup != nil && !r.pool.dedup.TryLockExecution(r.scheduleID) {
		log.WithFields(log.Fields{
			"project_id":  r.projectID,
			"schedule_id": r.scheduleID,
		}).Debug("schedule already executed by another node")
		// For one-time schedules the winning node deactivates/deletes
		// the schedule in the DB after execution. Refresh so this
		// node's cron picks up that change and drops the stale entry.
		if scheduleType == db.ScheduleTypeRunAt {
			r.pool.Refresh()
		}
		return
	}

	if schedule.RunsWorkflow() {
		r.runWorkflow(schedule)
	} else {
		r.runTemplate(schedule)
	}

	// For "RunAt" schedules, the schedule should only trigger once at the specified time and be deactivated afterwards.
	// Calling Refresh here ensures that after the job has fired, the pool reloads the active schedules
	// from the database (where this run-at schedule may now be disabled) so it is not executed again.
	if scheduleType == db.ScheduleTypeRunAt {
		r.pool.Refresh()
	}
}

// runTemplate starts a task of the schedule's template, with the schedule's
// task params when it has any. Cron and run_at schedules attribute the run to
// the scheduler trigger exactly as before.
func (r ScheduleRunner) runTemplate(schedule db.Schedule) {
	r.startTemplate(schedule, nil, audit.TriggerSchedule)
}

// RunFileEvent is the entry point for a coalesced file-event burst. It
// re-reads the schedule from the database first: a schedule that was deleted
// or deactivated after the watch was installed, or whose template was
// deleted, must not start a task. The HA dedup lock is taken like for any
// other schedule occurrence.
func (r ScheduleRunner) RunFileEvent(source FileTriggerSource) {
	schedule, err := r.pool.store.GetSchedule(r.projectID, r.scheduleID)
	if err != nil {
		log.WithError(err).WithFields(log.Fields{
			"context":     common_errors.GetErrorContext(),
			"project_id":  r.projectID,
			"schedule_id": r.scheduleID,
		}).Error("file trigger: failed to get schedule")
		return
	}

	if schedule.Type != db.ScheduleTypeFile {
		log.WithFields(log.Fields{
			"project_id":  r.projectID,
			"schedule_id": r.scheduleID,
			"type":        schedule.Type,
		}).Warn("file trigger: schedule is no longer a file trigger; skipping")
		return
	}

	if !schedule.Active {
		log.WithFields(source.logFields()).WithFields(log.Fields{
			"project_id":  r.projectID,
			"schedule_id": r.scheduleID,
		}).Debug("file trigger: schedule is disabled; skipping")
		return
	}

	// In HA mode, ensure only one node fires this coalesced burst. The lock
	// is advisory and best-effort, as for cron occurrences.
	if r.pool.dedup != nil && !r.pool.dedup.TryLockExecution(r.scheduleID) {
		log.WithFields(source.logFields()).WithFields(log.Fields{
			"project_id":  r.projectID,
			"schedule_id": r.scheduleID,
		}).Debug("file trigger already executed by another node")
		return
	}

	if schedule.RunsWorkflow() {
		// File triggers are created for templates only (the API validates
		// this); keep a safe path for any row that predates the rule.
		r.runWorkflow(schedule)
		return
	}

	r.startTemplate(schedule, &source, audit.TriggerFileEvent)
}

// startTemplate builds the task from the schedule's task params, stamps the
// schedule id, attaches the file trigger source when present, and enqueues
// the task through the pool's starter.
func (r ScheduleRunner) startTemplate(schedule db.Schedule, source *FileTriggerSource, trigger string) {
	logger := log.WithFields(log.Fields{
		"context":     "schedules",
		"project_id":  schedule.ProjectID,
		"schedule_id": schedule.ID,
	})

	if schedule.TemplateID == nil {
		logger.Error("schedule has no template")
		return
	}

	starter := r.pool.starter
	if starter == nil {
		logger.Error("task starter is not configured for the schedule pool")
		return
	}

	templateID := *schedule.TemplateID
	logger = logger.WithField("template_id", templateID)

	tpl, err := r.pool.store.GetTemplate(schedule.ProjectID, templateID)
	if err != nil {
		logger.WithError(err).Error("failed to get template")
		return
	}

	var task db.Task
	if schedule.TaskParams != nil {
		task = schedule.TaskParams.CreateTask(templateID)
	} else {
		task = db.Task{
			ProjectID:  schedule.ProjectID,
			TemplateID: templateID,
		}
	}
	task.ScheduleID = &schedule.ID

	if source != nil {
		if err = applyFileTriggerSource(&task, *source); err != nil {
			logger.WithError(err).Error("failed to attach file trigger source")
			return
		}
		logger = logger.WithFields(source.logFields())
	}

	_, err = starter.AddTaskFrom(
		audit.WithActor(context.Background(), audit.SystemActor(audit.ComponentScheduler)),
		trigger,
		task,
		nil,
		"",
		schedule.ProjectID,
		tpl.App.NeedTaskAlias(),
	)

	if err != nil {
		logger.WithError(err).Error("failed to add task")
	}
}

// runWorkflow starts a run of the schedule's workflow with the survey
// defaults. The start is attributed to the scheduler (audit actor) and to the
// schedule (task.schedule_id of the root task); a start the engine refuses —
// a required survey variable without a default, a workflow without a root —
// is logged, like a task the pool refuses.
func (r ScheduleRunner) runWorkflow(schedule db.Schedule) {
	logger := log.WithFields(log.Fields{
		"context":     "schedules",
		"project_id":  schedule.ProjectID,
		"schedule_id": schedule.ID,
		"workflow_id": *schedule.WorkflowID,
	})

	if r.pool.workflowRepo == nil || r.pool.workflowService == nil {
		logger.Error("Workflows are not available in this build")
		return
	}

	workflow, err := r.pool.workflowRepo.GetWorkflowTemplate(schedule.ProjectID, *schedule.WorkflowID)
	if err != nil {
		logger.WithError(err).Error("failed to load the schedule's workflow")
		return
	}
	if workflow.ID == 0 {
		// The open-source workflow store answers every lookup with an empty
		// template and no error: workflows are a Pro feature.
		logger.Error("Workflows are not available in this build")
		return
	}

	params := db.WorkflowRunParams{ScheduleID: &schedule.ID}

	ctx := audit.WithActor(context.Background(), audit.SystemActor(audit.ComponentScheduler))
	_, err = r.pool.workflowService.StartWorkflow(ctx, workflow, params, nil)
	if err != nil {
		logger.WithError(err).Error("failed to start workflow")
	}
}

// ScheduleDeduplicator prevents the same schedule from being executed on
// multiple nodes simultaneously in an HA cluster. When configured, each
// ScheduleRunner calls TryLockExecution before creating a task.
//
// The deduplication lock is intended to cover a *single execution attempt*
// of a schedule occurrence: a node should acquire the lock immediately
// before creating a task and release it once the attempt has either
// completed or failed. Implementations are free to choose the underlying
// mechanism (in‑memory, database, distributed store, etc.), but they should
// be robust to node failures and process restarts (for example by using
// leases with automatic expiry).
//
// Callers MUST treat the lock as advisory and best‑effort: if the
// implementation becomes unavailable or releases the lock early, at‑most‑once
// execution across the cluster is not guaranteed.
type ScheduleDeduplicator interface {
	// TryLockExecution attempts to acquire an execution lock for the given
	// schedule occurrence.
	//
	// Lock duration:
	//   - The lock is expected to remain held for the duration of the current
	//     schedule execution attempt (from just before task creation until
	//     the attempt finishes or fails).
	//   - Implementations will typically release the lock explicitly when the
	//     attempt ends and/or rely on a lease with automatic expiry to avoid
	//     permanent deadlocks.
	//
	// Timeouts and crash behavior:
	//   - If the node that acquired the lock crashes or loses connectivity,
	//     the behavior is implementation‑specific. Recommended practice is to
	//     use a finite TTL/lease so that the lock eventually expires and
	//     future executions can proceed.
	//
	// Idempotency:
	//   - TryLockExecution may be called multiple times for the same
	//     scheduleID (for example, after retries or rescheduling). The
	//     implementation SHOULD behave idempotently such that, for a single
	//     schedule occurrence, at most one call across the cluster returns
	//     true.
	//
	// Returns true if this node successfully acquired the lock and should
	// execute the schedule, and false otherwise.
	TryLockExecution(scheduleID int) bool
}

// taskStarter starts the task a schedule fires. *tasks.TaskPool is the
// production implementation; tests inject a recording fake so the trigger
// logic can be verified without running Ansible.
type taskStarter interface {
	AddTaskFrom(
		ctx context.Context,
		trigger string,
		taskObj db.Task,
		userID *int,
		username string,
		projectID int,
		needAlias bool,
	) (newTask db.Task, err error)
}

type SchedulePool struct {
	cron              *cron.Cron
	locker            sync.Locker
	dedup             ScheduleDeduplicator
	store             db.Store
	taskPool          *tasks.TaskPool
	starter           taskStarter
	fileTriggers      *fileTriggerManager
	encryptionService server.AccessKeyEncryptionService
	keyInstaller      db_lib.AccessKeyInstaller
	workflowRepo      db.WorkflowManager
	workflowService   pro_interfaces.WorkflowService
}

// SetDeduplicator configures a distributed schedule deduplicator for HA mode.
// When set, only one node in the cluster fires each schedule occurrence.
func (p *SchedulePool) SetDeduplicator(d ScheduleDeduplicator) {
	p.dedup = d
}

// SetWorkflowService wires the workflow store and engine a schedule with a
// workflow target starts its run through. Without them such a schedule only
// logs an error when it fires.
func (p *SchedulePool) SetWorkflowService(repo db.WorkflowManager, service pro_interfaces.WorkflowService) {
	p.workflowRepo = repo
	p.workflowService = service
}

func (p *SchedulePool) init() {
	loc, err := time.LoadLocation(util.Config.Schedule.Timezone)
	if err != nil {
		panic(err)
	}
	p.cron = cron.New(cron.WithLocation(loc))
	p.locker = &sync.Mutex{}
	p.fileTriggers = newFileTriggerManager(p)
}

func (p *SchedulePool) Refresh() {

	schedules, err := p.store.GetSchedules()

	if err != nil {
		log.WithError(err).WithFields(log.Fields{
			"context": common_errors.GetErrorContext(),
		}).Error("failed to get schedules")
		return
	}

	p.locker.Lock()
	defer p.locker.Unlock()

	p.clear()
	now := time.Now().In(p.cron.Location())
	for _, schedule := range schedules {
		scheduleType := schedule.Type
		if scheduleType == "" {
			scheduleType = db.ScheduleTypeCron
		}

		if schedule.RepositoryID == nil && !schedule.Active {
			continue
		}

		runner := CreateScheduleRunner(
			schedule.ProjectID,
			schedule.ID,
			p,
			p.encryptionService,
			p.keyInstaller,
		)

		switch scheduleType {
		case db.ScheduleTypeRunAt:
			if schedule.RunAt == nil {
				log.WithFields(log.Fields{
					"project_id":  schedule.ProjectID,
					"schedule_id": schedule.ID,
				}).Warn("run_at schedule has no run_at value")
				continue
			}

			runAt := schedule.RunAt.In(p.cron.Location())

			if !runAt.After(now) {
				if schedule.DeleteAfterRun {
					err = p.store.DeleteSchedule(schedule.ProjectID, schedule.ID)
					if err != nil && !errors.Is(err, db.ErrNotFound) {
						log.WithError(err).WithFields(log.Fields{
							"context":     common_errors.GetErrorContext(),
							"project_id":  schedule.ProjectID,
							"schedule_id": schedule.ID,
						}).Warn("failed to delete past run_at schedule")
					}
				} else if schedule.Active {
					err = p.store.SetScheduleActive(schedule.ProjectID, schedule.ID, false)
					if err != nil {
						log.WithError(err).WithFields(log.Fields{
							"context":     common_errors.GetErrorContext(),
							"project_id":  schedule.ProjectID,
							"schedule_id": schedule.ID,
						}).Warn("failed to deactivate past run_at schedule")
					}
				}
				continue
			}

			_, err = p.addOneTimeRunner(runner, runAt)
		case db.ScheduleTypeCron:
			if schedule.CronFormat == "" {
				continue
			}

			_, err = p.addRunner(runner, schedule.CronFormat)
		case db.ScheduleTypeFile:
			// File triggers are not cron jobs; the fileTriggerManager
			// reconciles their watchers from the same schedule list below.
			continue
		default:
			log.WithFields(log.Fields{
				"project_id":  schedule.ProjectID,
				"schedule_id": schedule.ID,
				"type":        schedule.Type,
			}).Warn("schedule has unsupported type")
			continue
		}

		if err != nil {
			log.WithError(err).WithFields(log.Fields{
				"context":     common_errors.GetErrorContext(),
				"project_id":  schedule.ProjectID,
				"schedule_id": schedule.ID,
			}).Errorf("failed to add schedule")
		}
	}

	// Reconcile filesystem watchers for active file-type schedules. This is a
	// diff against the live watch set, so a periodic Refresh (HA sync) does
	// not restart watches or reset coalescing windows.
	p.fileTriggers.reconcile(p, schedules)
}

func (p *SchedulePool) addRunner(runner ScheduleRunner, cronFormat string) (int, error) {
	id, err := p.cron.AddJob(cronFormat, runner)

	if err != nil {
		return 0, err
	}

	return int(id), nil
}

func (p *SchedulePool) addOneTimeRunner(runner ScheduleRunner, runAt time.Time) (int, error) {
	id := p.cron.Schedule(&oneTimeSchedule{runAt: runAt}, runner)

	return int(id), nil
}

func (p *SchedulePool) Run() {
	p.cron.Run()
}

func (p *SchedulePool) clear() {
	runners := p.cron.Entries()
	for _, r := range runners {
		p.cron.Remove(r.ID)
	}
}

func (p *SchedulePool) Destroy() {
	// Destroy is safe to call more than once (tests and process shutdown both
	// may invoke it): the cron pointer is cleared after stop and the watch
	// manager's close is a no-op once its map is empty.
	p.locker.Lock()
	defer p.locker.Unlock()

	if p.cron != nil {
		p.cron.Stop()
		p.clear()
		p.cron = nil
	}
	p.fileTriggers.closeAll()
}

func CreateSchedulePool(
	store db.Store,
	taskPool *tasks.TaskPool,
	keyInstaller db_lib.AccessKeyInstaller,
	encryptionService server.AccessKeyEncryptionService,
) SchedulePool {
	pool := SchedulePool{
		store:             store,
		taskPool:          taskPool,
		keyInstaller:      keyInstaller,
		encryptionService: encryptionService,
	}
	if taskPool != nil {
		pool.starter = taskPool
	}
	pool.init()
	pool.Refresh()
	return pool
}

func ValidateCronFormat(cronFormat string) error {
	_, err := cron.ParseStandard(cronFormat)
	return err
}
