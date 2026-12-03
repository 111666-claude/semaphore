package tasks

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newLimitExecutor builds a LocalExecutor whose inventory holds the nine fixed
// hosts and whose template/task carry the given Ansible params.
func newLimitExecutor(t *testing.T, tplParams db.AnsibleTemplateParams, taskParams *db.AnsibleTaskParams) *LocalExecutor {
	t.Helper()
	setupExecutorConfig(t)

	template := db.Template{
		ID:         11,
		ProjectID:  7,
		Playbook:   "site.yml",
		App:        db.AppAnsible,
		TaskParams: mustTaskParams(t, tplParams),
	}

	task := db.Task{ID: 42, TemplateID: 11, ProjectID: 7}
	if taskParams != nil {
		task.Params = mustTaskParams(t, *taskParams)
	}

	return &LocalExecutor{
		Task:      task,
		Template:  template,
		Inventory: nineHostInventory(),
	}
}

func mustTaskParams(t *testing.T, params any) db.MapStringAnyField {
	t.Helper()
	raw, err := json.Marshal(params)
	require.NoError(t, err)
	field := db.MapStringAnyField{}
	require.NoError(t, json.Unmarshal(raw, &field))
	return field
}

func limitArg(args []string) string {
	for _, arg := range args {
		if strings.HasPrefix(arg, "--limit=") {
			return strings.TrimPrefix(arg, "--limit=")
		}
	}
	return ""
}

func TestGetPlaybookArgs_TemplateDefaultRangeIsExpanded(t *testing.T) {
	executor := newLimitExecutor(t,
		db.AnsibleTemplateParams{Limit: []string{"web[01:03].example.com"}},
		nil,
	)

	args, _, err := executor.getPlaybookArgs("", nil)
	require.NoError(t, err)
	assert.Equal(t, "web01.example.com,web02.example.com,web03.example.com", limitArg(args))
}

func TestGetPlaybookArgs_ManualOverrideRangeIsExpanded(t *testing.T) {
	executor := newLimitExecutor(t,
		db.AnsibleTemplateParams{
			Limit:              []string{"web[01:03].example.com"},
			AllowOverrideLimit: true,
		},
		&db.AnsibleTaskParams{Limit: []string{"db[01:02].example.com"}},
	)

	args, _, err := executor.getPlaybookArgs("", nil)
	require.NoError(t, err)
	assert.Equal(t, "db01.example.com,db02.example.com", limitArg(args),
		"the task override replaces the template default and is expanded the same way")
}

func TestGetPlaybookArgs_OverrideWithoutFlagKeepsTemplateDefault(t *testing.T) {
	executor := newLimitExecutor(t,
		db.AnsibleTemplateParams{Limit: []string{"web[01:02].example.com"}},
		&db.AnsibleTaskParams{Limit: []string{"db[01:02].example.com"}},
	)

	args, _, err := executor.getPlaybookArgs("", nil)
	require.NoError(t, err)
	assert.Equal(t, "web01.example.com,web02.example.com", limitArg(args))
}

func TestGetPlaybookArgs_PlainLimitPatternPassesThrough(t *testing.T) {
	executor := newLimitExecutor(t,
		db.AnsibleTemplateParams{Limit: []string{"web", "web01.example.com"}},
		nil,
	)

	args, _, err := executor.getPlaybookArgs("", nil)
	require.NoError(t, err)
	assert.Equal(t, "web,web01.example.com", limitArg(args))
}

func TestGetPlaybookArgs_OutOfRangeFailsBeforeRunning(t *testing.T) {
	executor := newLimitExecutor(t,
		db.AnsibleTemplateParams{Limit: []string{"web[01:09].example.com"}},
		nil,
	)

	_, _, err := executor.getPlaybookArgs("", nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "web04.example.com")
}

func TestGetPlaybookArgs_InvalidRangeFails(t *testing.T) {
	executor := newLimitExecutor(t,
		db.AnsibleTemplateParams{Limit: []string{"web[09:01].example.com"}},
		nil,
	)

	_, _, err := executor.getPlaybookArgs("", nil)
	require.Error(t, err)
}

func TestGetPlaybookArgs_EmptyLimitAddsNoArgument(t *testing.T) {
	executor := newLimitExecutor(t, db.AnsibleTemplateParams{}, nil)

	args, _, err := executor.getPlaybookArgs("", nil)
	require.NoError(t, err)
	assert.Empty(t, limitArg(args))
}
