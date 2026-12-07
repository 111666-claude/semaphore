package schedules

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db/sql"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/services/tasks"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingFileStarter is the taskStarter fake for trigger tests: it records
// every task the pool asks to start and optionally persists them through the
// real store so task counts can be checked with SQL.
type recordingFileStarter struct {
	mu       sync.Mutex
	started  []db.Task
	triggers []string
	store    db.Store
}

func (s *recordingFileStarter) AddTaskFrom(
	_ context.Context,
	trigger string,
	taskObj db.Task,
	_ *int,
	_ string,
	_ int,
	_ bool,
) (db.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.triggers = append(s.triggers, trigger)
	taskObj.Created = time.Now()
	taskObj.Status = task_logger.TaskWaitingStatus

	if s.store != nil {
		created, err := s.store.CreateTask(taskObj, 0)
		if err != nil {
			return db.Task{}, err
		}
		taskObj = created
	}
	s.started = append(s.started, taskObj)
	return taskObj, nil
}

func (s *recordingFileStarter) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.started)
}

func (s *recordingFileStarter) snapshot() []db.Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.Task, len(s.started))
	copy(out, s.started)
	return out
}

func (s *recordingFileStarter) triggerKinds() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.triggers))
	copy(out, s.triggers)
	return out
}

// fileTriggerEnv wires a migrated SQLite store, a project/template and a
// SchedulePool with a recording starter around a real temporary watched
// directory. The production fsnotify watcher is used, so writes are real
// filesystem events.
type fileTriggerEnv struct {
	pool    *SchedulePool
	rec     *recordingFileStarter
	store   *sql.SqlDb
	project db.Project
	tpl     db.Template
	root    string
	watch   string
}

func newFileTriggerEnv(t *testing.T, coalesce string) *fileTriggerEnv {
	t.Helper()

	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	watch := filepath.Join(root, "inbox")
	require.NoError(t, os.MkdirAll(watch, 0o755))

	oldConfig := util.Config
	t.Cleanup(func() { util.Config = oldConfig })

	store := sql.InitConfigCreateTestStore()
	util.Config.Schedule = &util.ScheduleConfig{
		Timezone: "UTC",
		FileTrigger: &util.FileTriggerConfig{
			AllowedRoots:  []string{root},
			CoalesceDelay: coalesce,
		},
	}

	project, err := store.CreateProject(db.Project{Name: "file-trigger-project"})
	require.NoError(t, err)

	key, err := store.CreateAccessKey(db.AccessKey{
		Name: "none", Type: db.AccessKeyNone, ProjectID: &project.ID,
	})
	require.NoError(t, err)

	repo, err := store.CreateRepository(db.Repository{
		Name: "r", ProjectID: project.ID,
		GitURL: "git@example.com:r.git", GitBranch: "main", SSHKeyID: key.ID,
	})
	require.NoError(t, err)

	inventory, err := store.CreateInventory(db.Inventory{
		Name: "i", ProjectID: project.ID, Type: db.InventoryStatic,
	})
	require.NoError(t, err)

	tpl, err := store.CreateTemplate(db.Template{
		Name:         "deploy",
		ProjectID:    project.ID,
		RepositoryID: repo.ID,
		InventoryID:  &inventory.ID,
		Playbook:     "site.yml",
		App:          db.AppAnsible,
	})
	require.NoError(t, err)

	pool := CreateSchedulePool(
		store,
		&tasks.TaskPool{},
		&mockAccessKeyInstaller{},
		&mockEncryptionService{},
	)
	rec := &recordingFileStarter{store: store}
	pool.starter = rec
	// Rebind the shared manager to this caller-owned pool copy now that the
	// recording starter is injected (production wires dedup/workflow the same
	// way and calls Refresh again).
	pool.Refresh()
	t.Cleanup(pool.Destroy)

	return &fileTriggerEnv{
		pool:    &pool,
		rec:     rec,
		store:   store,
		project: project,
		tpl:     tpl,
		root:    root,
		watch:   watch,
	}
}

func (e *fileTriggerEnv) createSchedule(t *testing.T, name, watch string, events db.FileEventList, active bool) db.Schedule {
	t.Helper()
	schedule, err := e.store.CreateSchedule(db.Schedule{
		Name:       name,
		ProjectID:  e.project.ID,
		TemplateID: &e.tpl.ID,
		Type:       db.ScheduleTypeFile,
		WatchPath:  watch,
		FileEvents: events,
		Active:     active,
	})
	require.NoError(t, err)
	e.pool.Refresh()
	return schedule
}

func waitForTaskCount(t *testing.T, rec *recordingFileStarter, want int, msg string) {
	t.Helper()
	require.Eventually(t, func() bool {
		return rec.count() >= want
	}, 10*time.Second, 20*time.Millisecond, msg)
}

func taskCountInDB(t *testing.T, store *sql.SqlDb, scheduleID int) int64 {
	t.Helper()
	n, err := store.Sql().SelectInt(
		"select count(*) from task where schedule_id = ?", scheduleID)
	require.NoError(t, err)
	return n
}

// TestFileTrigger_ConsecutiveWritesCoalesceAndRestartResumes is the required
// end-to-end check: a temp watched directory, two consecutive writes after
// the creating write merge into exactly one task with the source preserved;
// destroying the pool and creating a new one over the same store and
// directory (simulated service restart) restores watching and a later burst
// starts a second task. Path boundaries are covered separately.
func TestFileTrigger_ConsecutiveWritesCoalesceAndRestartResumes(t *testing.T) {
	env := newFileTriggerEnv(t, "400ms")
	schedule := env.createSchedule(t, "inbox-watch", env.watch,
		db.FileEventList{db.FileEventCreate, db.FileEventWrite}, true)

	target := filepath.Join(env.watch, "drop.csv")

	// Creating write plus two consecutive writes to the same file: a burst
	// of create/write events inside one coalescing window.
	require.NoError(t, os.WriteFile(target, []byte("v1"), 0o644))
	require.NoError(t, os.WriteFile(target, []byte("v2-longer"), 0o644))
	require.NoError(t, os.WriteFile(target, []byte("v3-even-longer"), 0o644))

	waitForTaskCount(t, env.rec, 1, "the write burst must start one task")

	// Past the quiet window with no further events, the count stays one.
	time.Sleep(700 * time.Millisecond)
	assert.Equal(t, 1, env.rec.count(), "consecutive writes are merged into a single task")
	assert.Equal(t, []string{audit.TriggerFileEvent}, env.rec.triggerKinds(),
		"file-triggered tasks are attributed to the file_event trigger")

	startedTasks := env.rec.snapshot()
	require.Len(t, startedTasks, 1)
	started := startedTasks[0]
	require.NotNil(t, started.ScheduleID)
	assert.Equal(t, schedule.ID, *started.ScheduleID)
	assert.Contains(t, started.Message, target, "the task message preserves the trigger file path")
	assert.Contains(t, started.Message, "coalesced")

	var extraVars map[string]any
	require.NoError(t, json.Unmarshal([]byte(started.Environment), &extraVars))
	assert.Equal(t, db.ScheduleTypeFile, extraVars["semaphore_trigger"])
	trigger, ok := extraVars["semaphore_file_trigger"].(map[string]any)
	require.True(t, ok, "structured trigger source is passed as extra vars")
	assert.Equal(t, target, trigger["path"])
	assert.Equal(t, filepath.Base(target), trigger["name"])
	assert.Equal(t, env.watch, trigger["watch_path"])
	assert.Equal(t, schedule.Type, extraVars["semaphore_trigger"])
	assert.GreaterOrEqual(t, int(trigger["event_count"].(float64)), 2,
		"the coalesced burst counted the writes")

	assert.Equal(t, int64(1), taskCountInDB(t, env.store, schedule.ID),
		"exactly one task row was persisted for the burst")

	// --- Simulated service restart: tear the pool down and build a new one
	// over the same database and the same watched directory. ---
	env.pool.Destroy()

	rec2 := &recordingFileStarter{store: env.store}
	pool2 := CreateSchedulePool(
		env.store,
		&tasks.TaskPool{},
		&mockAccessKeyInstaller{},
		&mockEncryptionService{},
	)
	pool2.starter = rec2
	pool2.Refresh()
	t.Cleanup(pool2.Destroy)

	afterRestart := filepath.Join(env.watch, "after-restart.csv")
	require.NoError(t, os.WriteFile(afterRestart, []byte("restart-burst"), 0o644))

	waitForTaskCount(t, rec2, 1, "watch must be restored after the simulated restart")
	time.Sleep(700 * time.Millisecond)
	assert.Equal(t, 1, rec2.count(), "post-restart burst also coalesces to one task")

	tasks2 := rec2.snapshot()
	require.Len(t, tasks2, 1)
	assert.Contains(t, tasks2[0].Message, afterRestart, "post-restart source is preserved")
	assert.Equal(t, int64(2), taskCountInDB(t, env.store, schedule.ID),
		"one task per coalesced burst across the restart")
}

// TestValidateWatchPath_PathBoundary covers the path boundary rules: the
// watched directory must be absolute and inside an allowed root; parent,
// sibling, relative and symlink-escape paths are rejected; no roots means
// the trigger is disabled.
func TestValidateWatchPath_PathBoundary(t *testing.T) {
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	allowed := filepath.Join(root, "allowed")
	inbox := filepath.Join(allowed, "inbox")
	require.NoError(t, os.MkdirAll(inbox, 0o755))

	// A symlink inside the allowed root pointing outside must not pass.
	escapeLink := filepath.Join(allowed, "escape-link")
	require.NoError(t, os.Symlink(t.TempDir(), escapeLink))

	roots := []string{allowed}

	got, err := ValidateWatchPath(inbox, roots)
	require.NoError(t, err)
	assert.Equal(t, inbox, got)

	// The allowed root itself is a valid watch target.
	_, err = ValidateWatchPath(allowed, roots)
	assert.NoError(t, err)

	cases := []struct {
		name string
		path string
	}{
		{"parent of allowed root", root},
		{"sibling of allowed root", filepath.Join(root, "outside")},
		{"system directory", "/etc"},
		{"dotdot escape", filepath.Join(allowed, "..", "escape")},
		{"relative path", filepath.Join("allowed", "inbox")},
		{"symlink escaping the root", escapeLink},
		{"empty", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateWatchPath(tc.path, roots)
			assert.Error(t, err, "path %q must be rejected", tc.path)
		})
	}

	_, err = ValidateWatchPath(inbox, nil)
	assert.Error(t, err, "with no configured roots every path is rejected")
}

// TestValidateFileEvents_RejectsUnknownKinds verifies the event vocabulary.
func TestValidateFileEvents_RejectsUnknownKinds(t *testing.T) {
	events, err := ValidateFileEvents([]string{"Create", "write", "create"})
	require.NoError(t, err)
	assert.Equal(t, db.FileEventList{db.FileEventCreate, db.FileEventWrite}, events,
		"case is normalized and duplicates removed")

	_, err = ValidateFileEvents(nil)
	assert.Error(t, err)

	_, err = ValidateFileEvents([]string{"delete"})
	assert.Error(t, err, "only create/write/rename/remove are supported")
}

// TestFileTrigger_EventTypesAreFiltered verifies that a schedule subscribing
// only to create ignores writes to an existing file while still firing on new
// files.
func TestFileTrigger_EventTypesAreFiltered(t *testing.T) {
	env := newFileTriggerEnv(t, "250ms")
	schedule := env.createSchedule(t, "create-only", env.watch,
		db.FileEventList{db.FileEventCreate}, true)

	first := filepath.Join(env.watch, "a.txt")
	require.NoError(t, os.WriteFile(first, []byte("1"), 0o644))
	waitForTaskCount(t, env.rec, 1, "creating a file matches the create-only filter")

	// Two writes to the already-existing file are write events, not subscribed.
	require.NoError(t, os.WriteFile(first, []byte("22"), 0o644))
	require.NoError(t, os.WriteFile(first, []byte("333"), 0o644))
	time.Sleep(600 * time.Millisecond)
	assert.Equal(t, 1, env.rec.count(), "write-only activity must not fire a create-only trigger")

	second := filepath.Join(env.watch, "b.txt")
	require.NoError(t, os.WriteFile(second, []byte("new"), 0o644))
	waitForTaskCount(t, env.rec, 2, "a second new file fires again")
	time.Sleep(500 * time.Millisecond)
	assert.Equal(t, 2, env.rec.count())

	tasks := env.rec.snapshot()
	require.Len(t, tasks, 2)
	assert.Contains(t, tasks[0].Message, "a.txt")
	assert.Contains(t, tasks[1].Message, "b.txt")
	assert.Equal(t, int64(2), taskCountInDB(t, env.store, schedule.ID))
}

// TestFileTrigger_DisableAndDeleteGuards ensures a deactivated schedule and a
// deleted schedule/template never start a task, both through the fire-time
// reload guard and through watch reconciliation after Refresh.
func TestFileTrigger_DisableAndDeleteGuards(t *testing.T) {
	env := newFileTriggerEnv(t, "250ms")
	schedule := env.createSchedule(t, "guard", env.watch,
		db.FileEventList{db.FileEventCreate, db.FileEventWrite}, true)

	runner := CreateScheduleRunner(
		schedule.ProjectID, schedule.ID, env.pool,
		env.pool.encryptionService, env.pool.keyInstaller,
	)
	source := FileTriggerSource{
		WatchPath:  env.watch,
		Path:       filepath.Join(env.watch, "guard.txt"),
		Name:       "guard.txt",
		Event:      db.FileEventCreate,
		Events:     []string{db.FileEventCreate},
		EventCount: 1,
		FirstAt:    time.Now(),
		LastAt:     time.Now(),
	}

	// Active schedule + existing template: the guard path starts one task.
	runner.RunFileEvent(source)
	assert.Equal(t, 1, env.rec.count())

	// Disabling the schedule in the DB blocks the fire-time guard even if a
	// watch callback is already in flight.
	require.NoError(t, env.store.SetScheduleActive(schedule.ProjectID, schedule.ID, false))
	runner.RunFileEvent(source)
	assert.Equal(t, 1, env.rec.count(), "a disabled schedule must not start")

	// Refresh reconciles the watch away; a real write then produces nothing.
	env.pool.Refresh()
	liveFile := filepath.Join(env.watch, "while-disabled.txt")
	require.NoError(t, os.WriteFile(liveFile, []byte("x"), 0o644))
	time.Sleep(700 * time.Millisecond)
	assert.Equal(t, 1, env.rec.count(), "the removed watch must not deliver events")

	// Re-enabling and refreshing restores the watch.
	require.NoError(t, env.store.SetScheduleActive(schedule.ProjectID, schedule.ID, true))
	env.pool.Refresh()
	reEnabledFile := filepath.Join(env.watch, "while-enabled.txt")
	require.NoError(t, os.WriteFile(reEnabledFile, []byte("y"), 0o644))
	waitForTaskCount(t, env.rec, 2, "re-enabling restores the trigger")

	// Deleting the schedule makes the fire-time reload fail; no task starts.
	require.NoError(t, env.store.DeleteSchedule(schedule.ProjectID, schedule.ID))
	runner.RunFileEvent(source)
	assert.Equal(t, 2, env.rec.count(), "a deleted schedule must not start")

	// A schedule whose template was deleted cannot start either (the template
	// lookup guard; the FK may also cascade-delete the schedule).
	orphan := env.createSchedule(t, "orphan", env.watch,
		db.FileEventList{db.FileEventCreate}, true)
	require.NoError(t, env.store.DeleteTemplate(env.project.ID, env.tpl.ID))
	orphanRunner := CreateScheduleRunner(
		orphan.ProjectID, orphan.ID, env.pool,
		env.pool.encryptionService, env.pool.keyInstaller,
	)
	assert.NotPanics(t, func() { orphanRunner.RunFileEvent(source) })
	assert.Equal(t, 2, env.rec.count(), "a deleted template must not start a task")
}

// TestFileTrigger_ManagerReconcileDiffsSpec verifies that refreshing with the
// same schedules does not restart watches (the map keeps the same watch) and
// that a changed path replaces it.
func TestFileTrigger_ManagerReconcileDiffsSpec(t *testing.T) {
	env := newFileTriggerEnv(t, "250ms")
	schedule := env.createSchedule(t, "reconcile", env.watch,
		db.FileEventList{db.FileEventCreate}, true)

	mgr := env.pool.fileTriggers
	mgr.mu.Lock()
	first := mgr.watches[schedule.ID]
	mgr.mu.Unlock()
	require.NotNil(t, first)

	env.pool.Refresh()
	mgr.mu.Lock()
	second := mgr.watches[schedule.ID]
	mgr.mu.Unlock()
	assert.Same(t, first, second, "unchanged schedule keeps its watch")

	otherDir := filepath.Join(env.root, "other")
	require.NoError(t, os.MkdirAll(otherDir, 0o755))
	schedule.WatchPath = otherDir
	require.NoError(t, env.store.UpdateSchedule(schedule))
	env.pool.Refresh()

	mgr.mu.Lock()
	third := mgr.watches[schedule.ID]
	mgr.mu.Unlock()
	require.NotNil(t, third)
	assert.NotSame(t, first, third, "changed watch path replaces the watch")
	assert.Equal(t, otherDir, third.spec.WatchPath)
}
