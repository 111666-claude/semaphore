package schedules

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/util"
	log "github.com/sirupsen/logrus"
)

// FileTriggerSource describes the coalesced burst of filesystem events that
// started one task. It is the trigger source preserved on the task: the task
// message carries a human-readable summary and the task's extra variables
// carry the structured details (see applyFileTriggerSource).
type FileTriggerSource struct {
	// WatchPath is the directory the schedule watches (inside an allowed root).
	WatchPath string
	// Path is the path of the first matching event in the burst; the primary
	// trigger source.
	Path string
	// Name is filepath.Base(Path).
	Name string
	// Event is the kind of the first matching event (create/write/rename/remove).
	Event string
	// Events is the distinct event kinds observed in the coalesced burst.
	Events []string
	// Paths is the distinct event paths observed in the burst (usually one).
	Paths []string
	// EventCount is the number of matching events coalesced into the one run.
	EventCount int
	FirstAt    time.Time
	LastAt     time.Time
}

// Message is the human-readable trigger source stored on the task row.
func (s FileTriggerSource) Message() string {
	return fmt.Sprintf("File trigger %s on %s (%d event(s) coalesced)", s.Event, s.Path, s.EventCount)
}

func (s FileTriggerSource) logFields() log.Fields {
	return log.Fields{
		"context":       "file_trigger",
		"watch_path":    s.WatchPath,
		"trigger_path":  s.Path,
		"trigger_event": s.Event,
		"event_count":   s.EventCount,
	}
}

// ValidateWatchPath enforces the path boundary: watchPath must be absolute
// and equal to or inside one of the administrator-configured allowed roots.
// Lexical containment is checked first (so a path that does not exist yet is
// still bounded), then symlinks are resolved on both sides so a link escaping
// a root cannot pass. The cleaned path is returned.
func ValidateWatchPath(watchPath string, allowedRoots []string) (string, error) {
	watchPath = strings.TrimSpace(watchPath)
	if watchPath == "" {
		return "", fmt.Errorf("watch_path is required for a file trigger")
	}
	if !filepath.IsAbs(watchPath) {
		return "", fmt.Errorf("watch_path %q must be an absolute path", watchPath)
	}

	p := filepath.Clean(watchPath)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = filepath.Clean(real)
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("cannot resolve watch_path %q: %w", watchPath, err)
	}

	if len(allowedRoots) == 0 {
		return "", fmt.Errorf("no file trigger roots are configured: set schedule.file_trigger.allowed_roots in the Semaphore configuration")
	}

	for _, root := range allowedRoots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		r := filepath.Clean(root)
		if !filepath.IsAbs(r) {
			if abs, err := filepath.Abs(r); err == nil {
				r = filepath.Clean(abs)
			}
		}
		if real, err := filepath.EvalSymlinks(r); err == nil {
			r = filepath.Clean(real)
		}
		if pathWithinRoot(r, p) {
			return p, nil
		}
	}

	return "", fmt.Errorf("watch_path %q is outside the allowed file trigger roots [%s]",
		watchPath, strings.Join(allowedRoots, ", "))
}

// pathWithinRoot reports whether p is root itself or below it. Both paths must
// be cleaned; a ".." escape or an absolute rel is rejected.
func pathWithinRoot(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(rel)
}

// ValidateFileEvents normalizes and validates the subscribed event kinds.
func ValidateFileEvents(events []string) (db.FileEventList, error) {
	return db.NormalizeFileEvents(events)
}

// FileEvent is one normalized filesystem event delivered by a fileWatcher.
type FileEvent struct {
	Path string
	Kind string
	At   time.Time
}

// fileWatcher is the event source behind a fileTriggerWatch. The production
// implementation wraps fsnotify; tests may supply a fake.
type fileWatcher interface {
	Events() <-chan FileEvent
	Close() error
}

// fsnotifyWatcher adapts an fsnotify.Watcher to normalized FileEvents.
type fsnotifyWatcher struct {
	w         *fsnotify.Watcher
	events    chan FileEvent
	done      chan struct{}
	closeOnce sync.Once
}

func newFSNotifyWatcher(watchPath string) (fileWatcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	if err := w.Add(watchPath); err != nil {
		_ = w.Close()
		return nil, err
	}

	fw := &fsnotifyWatcher{
		w:      w,
		events: make(chan FileEvent, 256),
		done:   make(chan struct{}),
	}
	go fw.pump()
	return fw, nil
}

func (fw *fsnotifyWatcher) Events() <-chan FileEvent {
	return fw.events
}

func (fw *fsnotifyWatcher) Close() error {
	fw.closeOnce.Do(func() {
		close(fw.done)
	})
	return fw.w.Close()
}

func (fw *fsnotifyWatcher) pump() {
	defer close(fw.events)

	for {
		select {
		case ev, ok := <-fw.w.Events:
			if !ok {
				return
			}
			kind := fsnotifyEventKind(ev.Op)
			if kind == "" {
				continue
			}
			select {
			case fw.events <- FileEvent{Path: ev.Name, Kind: kind, At: time.Now()}:
			case <-fw.done:
				return
			}
		case err, ok := <-fw.w.Errors:
			if !ok {
				return
			}
			log.WithError(err).Debug("file trigger watcher error")
		case <-fw.done:
			return
		}
	}
}

// fsnotifyEventKind maps an fsnotify operation bitmask onto the supported
// event vocabulary. CHMOD is folded into write: a metadata change usually
// accompanies a content change and should participate in the same burst.
func fsnotifyEventKind(op fsnotify.Op) string {
	switch {
	case op&fsnotify.Create != 0:
		return db.FileEventCreate
	case op&fsnotify.Write != 0:
		return db.FileEventWrite
	case op&fsnotify.Rename != 0:
		return db.FileEventRename
	case op&fsnotify.Remove != 0:
		return db.FileEventRemove
	case op&fsnotify.Chmod != 0:
		return db.FileEventWrite
	default:
		return ""
	}
}

// fileWatchSpec is the reconciled, validated configuration of one watch.
type fileWatchSpec struct {
	ScheduleID int
	ProjectID  int
	WatchPath  string
	Events     map[string]bool
	Delay      time.Duration
}

func (s fileWatchSpec) equal(o fileWatchSpec) bool {
	if s.ScheduleID != o.ScheduleID || s.ProjectID != o.ProjectID ||
		s.WatchPath != o.WatchPath || s.Delay != o.Delay {
		return false
	}
	if len(s.Events) != len(o.Events) {
		return false
	}
	for k := range s.Events {
		if !o.Events[k] {
			return false
		}
	}
	return true
}

func buildFileWatchSpec(schedule db.Schedule, roots []string) (fileWatchSpec, error) {
	watchPath, err := ValidateWatchPath(schedule.WatchPath, roots)
	if err != nil {
		return fileWatchSpec{}, err
	}

	events, err := ValidateFileEvents(schedule.FileEvents)
	if err != nil {
		return fileWatchSpec{}, err
	}

	kinds := make(map[string]bool, len(events))
	for _, kind := range events {
		kinds[kind] = true
	}

	return fileWatchSpec{
		ScheduleID: schedule.ID,
		ProjectID:  schedule.ProjectID,
		WatchPath:  watchPath,
		Events:     kinds,
		Delay:      util.Config.Schedule.FileTriggerCoalesceDelay(),
	}, nil
}

// fileTriggerWatch runs one coalescing event loop for one schedule.
type fileTriggerWatch struct {
	spec   fileWatchSpec
	watch  fileWatcher
	fire   func(fileWatchSpec, FileTriggerSource)
	stopCh chan struct{}
	wg     sync.WaitGroup
}

func newFileTriggerWatch(spec fileWatchSpec, watch fileWatcher, fire func(fileWatchSpec, FileTriggerSource)) *fileTriggerWatch {
	w := &fileTriggerWatch{
		spec:   spec,
		watch:  watch,
		fire:   fire,
		stopCh: make(chan struct{}),
	}
	w.wg.Add(1)
	go w.run()
	return w
}

// stop signals the loop and closes the underlying watcher, then waits for
// the loop (and any in-flight task start) to finish.
func (w *fileTriggerWatch) stop() {
	select {
	case <-w.stopCh:
	default:
		close(w.stopCh)
	}
	_ = w.watch.Close()
	w.wg.Wait()
}

func (w *fileTriggerWatch) matches(ev FileEvent) bool {
	return w.spec.Events[ev.Kind]
}

// run consumes events, merges a burst into one FileTriggerSource and fires
// once after w.spec.Delay without a new matching event.
func (w *fileTriggerWatch) run() {
	defer w.wg.Done()

	timer := time.NewTimer(w.spec.Delay)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	var burst *FileTriggerSource

	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(w.spec.Delay)
	}

	for {
		select {
		case ev, ok := <-w.watch.Events():
			if !ok {
				return
			}
			if !w.matches(ev) {
				continue
			}
			// Defense in depth: the watcher is attached to the validated
			// directory, but never trust an event path outside the boundary.
			if !pathWithinRoot(w.spec.WatchPath, filepath.Clean(ev.Path)) {
				log.WithFields(log.Fields{
					"schedule_id": w.spec.ScheduleID,
					"event_path":  ev.Path,
					"watch_path":  w.spec.WatchPath,
				}).Warn("file event outside the watched directory boundary; ignored")
				continue
			}

			now := time.Now()
			if burst == nil {
				burst = &FileTriggerSource{
					WatchPath:  w.spec.WatchPath,
					Path:       ev.Path,
					Name:       filepath.Base(ev.Path),
					Event:      ev.Kind,
					Events:     []string{ev.Kind},
					Paths:      []string{ev.Path},
					EventCount: 1,
					FirstAt:    now,
					LastAt:     now,
				}
			} else {
				burst.EventCount++
				burst.LastAt = now
				if !slices.Contains(burst.Events, ev.Kind) {
					burst.Events = append(burst.Events, ev.Kind)
				}
				if !slices.Contains(burst.Paths, ev.Path) {
					burst.Paths = append(burst.Paths, ev.Path)
				}
			}
			resetTimer()

		case <-timer.C:
			if burst != nil {
				src := *burst
				burst = nil
				w.fire(w.spec, src)
			}

		case <-w.stopCh:
			return
		}
	}
}

// fileTriggerManager reconciles the set of active file-trigger schedules with
// live watchers. It is owned by a SchedulePool; Refresh calls reconcile after
// reloading schedules from the database, so CRUD changes and process restarts
// converge the watch set.
//
// SchedulePool is a value type copied into request contexts and test
// fixtures, while the manager is shared by pointer. pool therefore tracks the
// most recent Refresh receiver atomically: the constructor's internal pool is
// replaced by the live pool the caller wires (starter, deduplicator) and
// refreshes, mirroring how cron runners are rebuilt on every Refresh.
type fileTriggerManager struct {
	pool     atomic.Pointer[SchedulePool]
	mu       sync.Mutex
	watches  map[int]*fileTriggerWatch
	newWatch func(watchPath string) (fileWatcher, error)
}

func newFileTriggerManager(pool *SchedulePool) *fileTriggerManager {
	m := &fileTriggerManager{
		watches:  make(map[int]*fileTriggerWatch),
		newWatch: newFSNotifyWatcher,
	}
	m.pool.Store(pool)
	return m
}

// reconcile installs, replaces or removes watchers so the live set matches
// the active file-type schedules. Schedules that fail validation (for example
// a path outside the current allowed roots after a config change or a
// restored backup) are logged and skipped; they are retried on the next
// Refresh.
func (m *fileTriggerManager) reconcile(pool *SchedulePool, schedules []db.Schedule) {
	if m == nil {
		return
	}
	m.pool.Store(pool)

	roots := util.Config.Schedule.FileTriggerAllowedRoots()

	desired := make(map[int]db.Schedule, len(schedules))
	for _, schedule := range schedules {
		if !schedule.IsFileTrigger() || !schedule.Active {
			continue
		}
		desired[schedule.ID] = schedule
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Remove watches whose schedule disappeared, was deactivated or changed.
	for id, watch := range m.watches {
		schedule, ok := desired[id]
		if !ok {
			watch.stop()
			delete(m.watches, id)
			continue
		}

		spec, err := buildFileWatchSpec(schedule, roots)
		if err != nil || !spec.equal(watch.spec) {
			if err != nil {
				log.WithError(err).WithField("schedule_id", id).Warn("file trigger watcher spec invalid; stopping watch")
			}
			watch.stop()
			delete(m.watches, id)
		}
	}

	// Start watches for new or changed schedules.
	for id, schedule := range desired {
		if _, exists := m.watches[id]; exists {
			continue
		}

		spec, err := buildFileWatchSpec(schedule, roots)
		if err != nil {
			log.WithError(err).WithFields(log.Fields{
				"project_id":  schedule.ProjectID,
				"schedule_id": schedule.ID,
				"watch_path":  schedule.WatchPath,
			}).Warn("not starting file trigger watcher")
			continue
		}

		watcher, err := m.newWatch(spec.WatchPath)
		if err != nil {
			log.WithError(err).WithFields(log.Fields{
				"project_id":  spec.ProjectID,
				"schedule_id": spec.ScheduleID,
				"watch_path":  spec.WatchPath,
			}).Error("failed to start file trigger watcher")
			continue
		}

		watch := newFileTriggerWatch(spec, watcher, m.fire)
		m.watches[id] = watch

		log.WithFields(log.Fields{
			"context":     "file_trigger",
			"project_id":  spec.ProjectID,
			"schedule_id": spec.ScheduleID,
			"watch_path":  spec.WatchPath,
			"events":      slices.Sorted(maps.Keys(spec.Events)),
			"coalesce":    spec.Delay.String(),
		}).Info("file trigger watching directory")
	}
}

// closeAll stops every watcher.
func (m *fileTriggerManager) closeAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, watch := range m.watches {
		watch.stop()
		delete(m.watches, id)
	}
}

// fire is the watch callback: it hands the coalesced source to a fresh
// ScheduleRunner bound to the current pool, which re-reads the schedule from
// the database before starting the task (delete/disable/target guards).
func (m *fileTriggerManager) fire(spec fileWatchSpec, source FileTriggerSource) {
	pool := m.pool.Load()
	if pool == nil {
		log.WithFields(source.logFields()).WithField("schedule_id", spec.ScheduleID).
			Error("file trigger manager has no pool; dropping burst")
		return
	}

	logger := log.WithFields(source.logFields()).WithFields(log.Fields{
		"project_id":  spec.ProjectID,
		"schedule_id": spec.ScheduleID,
	})
	logger.Info("coalesced file events triggered a schedule run")

	runner := CreateScheduleRunner(
		spec.ProjectID,
		spec.ScheduleID,
		pool,
		pool.encryptionService,
		pool.keyInstaller,
	)
	runner.RunFileEvent(source)
}

// applyFileTriggerSource records the trigger source on the task: the message
// is the readable source (when the schedule's task params did not set one),
// and reserved extra variables carry the structured burst details to the
// playbook. The schedule's own task environment JSON is merged, not replaced.
func applyFileTriggerSource(task *db.Task, source FileTriggerSource) error {
	if task.Message == "" {
		task.Message = source.Message()
	}

	extraVars := make(map[string]any)
	if strings.TrimSpace(task.Environment) != "" {
		if err := json.Unmarshal([]byte(task.Environment), &extraVars); err != nil {
			return fmt.Errorf("schedule task environment is not a JSON object: %w", err)
		}
	}

	extraVars["semaphore_trigger"] = db.ScheduleTypeFile
	extraVars["semaphore_file_path"] = source.Path
	extraVars["semaphore_file_event"] = source.Event
	extraVars["semaphore_file_trigger"] = map[string]any{
		"watch_path":  source.WatchPath,
		"path":        source.Path,
		"name":        source.Name,
		"event":       source.Event,
		"events":      source.Events,
		"paths":       source.Paths,
		"event_count": source.EventCount,
		"first_at":    source.FirstAt.UTC().Format(time.RFC3339Nano),
		"last_at":     source.LastAt.UTC().Format(time.RFC3339Nano),
	}

	raw, err := json.Marshal(extraVars)
	if err != nil {
		return err
	}
	task.Environment = string(raw)
	return nil
}
