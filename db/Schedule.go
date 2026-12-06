package db

import (
	"time"

	"github.com/semaphoreui/semaphore/pkg/common_errors"
)

const (
	// ScheduleTypeCron is the default recurring schedule driven by a cron
	// expression in CronFormat, evaluated in the instance-wide
	// schedule.timezone.
	ScheduleTypeCron = ""
	// ScheduleTypeRunAt is a one-off schedule at an absolute instant (RunAt).
	ScheduleTypeRunAt = "run_at"
	// ScheduleTypeMonthlyWeekday is a calendar schedule for the Nth (or
	// last) weekday of every month, expressed as a local wall-clock time in
	// the schedule's own Timezone. The timing fields are Weekday (Go
	// time.Weekday numbering, 0=Sunday..6=Saturday), MonthWeek (1..5 = the
	// Nth occurrence; -1 = the last occurrence) and LocalHour/LocalMinute.
	ScheduleTypeMonthlyWeekday = "monthly_weekday"
)

// MonthlyWeekLast is the MonthWeek value that selects the last occurrence of
// Weekday in the month.
const MonthlyWeekLast = -1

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

	// Timezone is the IANA zone (e.g. "Europe/London") in which the
	// monthly_weekday schedule's LocalHour/LocalMinute wall time is
	// interpreted. Empty for cron and run_at schedules, which keep their
	// existing semantics (the global schedule.timezone for cron, an absolute
	// instant for run_at).
	Timezone string `db:"timezone" json:"timezone"`
	// Weekday is the weekday of a monthly_weekday rule in Go time.Weekday
	// numbering: 0=Sunday, 1=Monday, ..., 6=Saturday.
	Weekday int `db:"weekday" json:"weekday"`
	// MonthWeek selects the occurrence: 1..5 is the Nth weekday of the
	// month (a month with fewer than MonthWeek occurrences has no match and
	// is skipped); MonthlyWeekLast (-1) is the last weekday of the month.
	MonthWeek int `db:"month_week" json:"month_week"`
	// LocalHour and LocalMinute are the scheduled local wall-clock time in
	// Timezone (24-hour clock).
	LocalHour   int `db:"local_hour" json:"local_hour"`
	LocalMinute int `db:"local_minute" json:"local_minute"`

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

	return nil
}

// RunsWorkflow reports whether the schedule starts a workflow rather than a
// task template.
func (s *Schedule) RunsWorkflow() bool {
	return s.WorkflowID != nil
}
