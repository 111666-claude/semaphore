package db

import (
	"database/sql/driver"
	"fmt"
	"strings"
	"time"

	"github.com/semaphoreui/semaphore/pkg/common_errors"
)

const (
	ScheduleTypeCron  = ""
	ScheduleTypeRunAt = "run_at"
	// ScheduleTypeFile is a trigger that starts the target when a watched
	// directory reports a matching filesystem event.
	ScheduleTypeFile = "file"
)

// File event kinds a file-trigger schedule may subscribe to.
const (
	FileEventCreate = "create"
	FileEventWrite  = "write"
	FileEventRename = "rename"
	FileEventRemove = "remove"
)

// SupportedFileEvents is the ordered, validated vocabulary of file event
// kinds. The API and the watcher map fsnotify operations onto it.
var SupportedFileEvents = []string{
	FileEventCreate,
	FileEventWrite,
	FileEventRename,
	FileEventRemove,
}

// FileEventList is the set of event kinds a file trigger subscribes to. It is
// stored in project__schedule.file_events as a comma-separated VARCHAR and
// exchanged with JSON clients as a string array.
type FileEventList []string

// Scan implements sql.Scanner for the comma-separated column.
func (l *FileEventList) Scan(src any) error {
	if src == nil {
		*l = nil
		return nil
	}

	var raw string
	switch v := src.(type) {
	case string:
		raw = v
	case []byte:
		raw = string(v)
	default:
		return fmt.Errorf("unsupported scan type %T for FileEventList", src)
	}

	if strings.TrimSpace(raw) == "" {
		*l = nil
		return nil
	}

	parts := strings.Split(raw, ",")
	out := make(FileEventList, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	*l = out
	return nil
}

// Value implements driver.Valuer for the comma-separated column.
func (l FileEventList) Value() (driver.Value, error) {
	if len(l) == 0 {
		return nil, nil
	}
	return strings.Join(l, ","), nil
}

// Contains reports whether the list subscribes to kind.
func (l FileEventList) Contains(kind string) bool {
	for _, e := range l {
		if e == kind {
			return true
		}
	}
	return false
}

// NormalizeFileEvents validates the requested event kinds, lower-cases and
// trims them, and removes duplicates while preserving the first order.
func NormalizeFileEvents(events []string) (FileEventList, error) {
	if len(events) == 0 {
		return nil, common_errors.NewValidationError("A file trigger must subscribe to at least one event type")
	}

	known := make(map[string]bool, len(SupportedFileEvents))
	for _, e := range SupportedFileEvents {
		known[e] = true
	}

	seen := make(map[string]bool, len(events))
	out := make(FileEventList, 0, len(events))
	for _, event := range events {
		event = strings.ToLower(strings.TrimSpace(event))
		if !known[event] {
			return nil, common_errors.NewValidationError(
				fmt.Sprintf("Unsupported file event type %q; supported: %s", event, strings.Join(SupportedFileEvents, ", ")))
		}
		if seen[event] {
			continue
		}
		seen[event] = true
		out = append(out, event)
	}
	return out, nil
}

type Schedule struct {
	ID        int `db:"id" json:"id" backup:"-"`
	ProjectID int `db:"project_id" json:"project_id" backup:"-"`

	// TemplateID is the task template the schedule starts. Exactly one of
	// TemplateID and WorkflowID is set; the store refuses anything else.
	TemplateID *int `db:"template_id" json:"template_id" backup:"-"`
	// WorkflowID is the workflow (a project__workflow_template row) the
	// schedule starts instead of a template. The run gets the workflow's
	// survey defaults; TaskParams do not apply and are dropped by the store.
	WorkflowID *int `db:"workflow_id" json:"workflow_id" backup:"-"`

	CronFormat     string `db:"cron_format" json:"cron_format"`
	Name           string `db:"name" json:"name"`
	Active         bool   `db:"active" json:"active"`
	Type           string `db:"type" json:"type"`
	DeleteAfterRun bool   `db:"delete_after_run" json:"delete_after_run"`

	// WatchPath is the directory a Type == ScheduleTypeFile trigger watches.
	// It must be equal to or inside one of the server-configured
	// schedule.file_trigger.allowed_roots.
	WatchPath string `db:"watch_path" json:"watch_path,omitempty"`
	// FileEvents are the event kinds (create/write/rename/remove) the trigger
	// reacts to. Empty for cron and run_at schedules.
	FileEvents FileEventList `db:"file_events" json:"file_events,omitempty"`

	LastCommitHash *string    `db:"last_commit_hash" json:"-" backup:"-"`
	RepositoryID   *int       `db:"repository_id" json:"repository_id" backup:"-"`
	RunAt          *time.Time `db:"run_at" json:"run_at,omitempty"`

	TaskParamsID *int        `db:"task_params_id" json:"-" backup:"-"`
	TaskParams   *TaskParams `db:"-" json:"task_params,omitempty" backup:"task_params"`
}

// ScheduleWithTpl is a schedule as the project list returns it: with the name
// of its target. TemplateName is empty for a workflow schedule and
// WorkflowName for a template one.
type ScheduleWithTpl struct {
	Schedule
	TemplateName string `db:"tpl_name" json:"tpl_name"`
	WorkflowName string `db:"wf_name" json:"wf_name"`
}

func (s *Schedule) Validate() error {
	if s.TemplateID == nil && s.WorkflowID == nil {
		return common_errors.NewValidationError("Schedule must run a template or a workflow")
	}

	if s.TemplateID != nil && s.WorkflowID != nil {
		return common_errors.NewValidationError("Schedule can run either a template or a workflow, not both")
	}

	// A commit checker polls the repository of its template; a workflow has
	// no single repository to poll.
	if s.WorkflowID != nil && s.RepositoryID != nil {
		return common_errors.NewValidationError("Schedule that runs a workflow cannot check a repository for commits")
	}

	if s.Type == ScheduleTypeFile {
		if s.WorkflowID != nil {
			return common_errors.NewValidationError("A file event trigger can run a template only")
		}
		if s.RepositoryID != nil {
			return common_errors.NewValidationError("A file event trigger cannot check a repository for commits")
		}
		if strings.TrimSpace(s.WatchPath) == "" {
			return common_errors.NewValidationError("A file event trigger must set watch_path")
		}
		if _, err := NormalizeFileEvents(s.FileEvents); err != nil {
			return err
		}
	}

	return nil
}

// RunsWorkflow reports whether the schedule starts a workflow rather than a
// task template.
func (s *Schedule) RunsWorkflow() bool {
	return s.WorkflowID != nil
}

// IsFileTrigger reports whether the schedule is a filesystem event trigger.
func (s *Schedule) IsFileTrigger() bool {
	return s.Type == ScheduleTypeFile
}
