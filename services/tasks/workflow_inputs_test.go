package tasks

import (
	"strings"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func artifactsDocument(values string) *string {
	doc := `{"values":` + values + `}`
	return &doc
}

func runTaskRow(id int, status task_logger.TaskStatus, runID int, artifacts *string) db.TaskWithTpl {
	return db.TaskWithTpl{
		Task: db.Task{
			ID:            id,
			ProjectID:     7,
			WorkflowRunID: &runID,
			Status:        status,
			Artifacts:     artifacts,
		},
	}
}

func TestResolveWorkflowInputs_OnlySuccessfulTasksOfTheSameRun(t *testing.T) {
	runID := 42
	success := runTaskRow(1, task_logger.TaskSuccessStatus, runID, artifactsDocument(`{"build_version":"1.2.3"}`))
	failed := runTaskRow(2, task_logger.TaskFailStatus, runID, artifactsDocument(`{"build_version":"WRONG-FAILED"}`))
	running := runTaskRow(3, task_logger.TaskRunningStatus, runID, artifactsDocument(`{"build_version":"WRONG-RUNNING"}`))
	waiting := runTaskRow(4, task_logger.TaskWaitingStatus, runID, artifactsDocument(`{"build_version":"WRONG-WAITING"}`))
	current := runTaskRow(5, task_logger.TaskRunningStatus, runID, artifactsDocument(`{"build_version":"WRONG-SELF"}`))

	resolution, notes, err := ResolveWorkflowInputs([]db.TaskWithTpl{failed, running, waiting, success, current}, 5)
	require.NoError(t, err)

	assert.Equal(t, map[string]any{"build_version": "1.2.3"}, resolution.Values)
	assert.Empty(t, notes)
}

func TestResolveWorkflowInputs_DeterministicPrecedence_TaskCreatedLatestWins(t *testing.T) {
	runID := 9
	// Deliberately shuffled: resolution must not depend on slice order.
	older := runTaskRow(10, task_logger.TaskSuccessStatus, runID, artifactsDocument(`{"build_version":"1.0.0","only_older":"keep"}`))
	newer := runTaskRow(20, task_logger.TaskSuccessStatus, runID, artifactsDocument(`{"build_version":"2.0.0"}`))
	middle := runTaskRow(15, task_logger.TaskSuccessStatus, runID, artifactsDocument(`{"build_version":"1.5.0"}`))

	resolution, _, err := ResolveWorkflowInputs([]db.TaskWithTpl{newer, older, middle}, 30)
	require.NoError(t, err)

	assert.Equal(t, "2.0.0", resolution.Values["build_version"], "the highest task id (created latest) wins, not the last finished one")
	assert.Equal(t, "keep", resolution.Values["only_older"])
	source := resolution.Sources["build_version"]
	assert.Equal(t, 20, source.WinnerTaskID)
	assert.ElementsMatch(t, []int{10, 15}, source.LoserTaskIDs)

	// The same input in any order gives the same result — the HA guarantee.
	reversed, _, err := ResolveWorkflowInputs([]db.TaskWithTpl{middle, newer, older}, 30)
	require.NoError(t, err)
	assert.Equal(t, resolution.Values, reversed.Values)
	assert.Equal(t, resolution.Sources, reversed.Sources)
}

func TestResolveWorkflowInputs_TwoParallelBranchesFixedValues(t *testing.T) {
	// The hand-off check: two parallel branches each write a fixed version,
	// the downstream task receives both keys and sees the defined winner on
	// the shared key.
	runID := 11
	branchA := runTaskRow(1, task_logger.TaskSuccessStatus, runID,
		artifactsDocument(`{"build_version":"v-A-100","branch_a_marker":"A"}`))
	branchB := runTaskRow(2, task_logger.TaskSuccessStatus, runID,
		artifactsDocument(`{"build_version":"v-B-200","branch_b_marker":"B"}`))

	resolution, _, err := ResolveWorkflowInputs([]db.TaskWithTpl{branchA, branchB}, 3)
	require.NoError(t, err)

	assert.Equal(t, "v-B-200", resolution.Values["build_version"])
	assert.Equal(t, "A", resolution.Values["branch_a_marker"])
	assert.Equal(t, "B", resolution.Values["branch_b_marker"])
}

func TestResolveWorkflowInputs_EmptyAndMalformedDocuments(t *testing.T) {
	runID := 5
	empty := runTaskRow(1, task_logger.TaskSuccessStatus, runID, nil)
	blank := runTaskRow(2, task_logger.TaskSuccessStatus, runID, ptr(""))
	good := runTaskRow(3, task_logger.TaskSuccessStatus, runID, artifactsDocument(`{"k":"v"}`))
	malformed := runTaskRow(4, task_logger.TaskSuccessStatus, runID, ptr("{not json"))

	resolution, notes, err := ResolveWorkflowInputs([]db.TaskWithTpl{empty, blank, good, malformed}, 9)
	require.NoError(t, err, "one bad document must not fail the whole resolution")
	assert.Equal(t, map[string]any{"k": "v"}, resolution.Values)
	require.Len(t, notes, 1)
	assert.Contains(t, notes[0], "task #4")
	assert.Contains(t, notes[0], "ignored")
}

func TestResolveWorkflowInputs_NullAndOversizedValuesIgnored(t *testing.T) {
	runID := 6
	doc := `{"values":{"good":"kept","nullish":null,"big":"` + strings.Repeat("x", maxWorkflowInputValueBytes) + `"}}`
	producer := runTaskRow(1, task_logger.TaskSuccessStatus, runID, &doc)

	resolution, notes, err := ResolveWorkflowInputs([]db.TaskWithTpl{producer}, 2)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"good": "kept"}, resolution.Values)
	joined := strings.Join(notes, "\n")
	assert.Contains(t, joined, `"nullish"`)
	assert.Contains(t, joined, `"big"`)
	assert.NotContains(t, joined, strings.Repeat("x", 50), "notes never embed the value")
}

func TestResolveWorkflowInputs_TotalLimitFails(t *testing.T) {
	runID := 7
	// 9 values of ~30 KB each stay under the per-value limit but cross the
	// per-task total.
	values := strings.Builder{}
	values.WriteString("{")
	for i := range 9 {
		if i > 0 {
			values.WriteString(",")
		}
		values.WriteString(`"k`)
		values.WriteByte('a' + byte(i))
		values.WriteString(`":"`)
		values.WriteString(strings.Repeat("y", 30*1024))
		values.WriteString(`"`)
	}
	values.WriteString("}")
	producer := runTaskRow(1, task_logger.TaskSuccessStatus, runID, artifactsDocument(values.String()))

	_, _, err := ResolveWorkflowInputs([]db.TaskWithTpl{producer}, 2)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "limit")
}

func TestResolveWorkflowInputs_NoUpstream(t *testing.T) {
	resolution, notes, err := ResolveWorkflowInputs(nil, 1)
	require.NoError(t, err)
	assert.Empty(t, resolution.Values)
	assert.Empty(t, notes)
}

func TestWorkflowInputLogLines_NeverPrintValuesAndMarkSensitive(t *testing.T) {
	resolution := WorkflowInputResolution{
		Values: map[string]any{
			"token": "super-secret-value",
			"build": "1.2.3",
		},
		Sensitive: map[string]bool{"token": true},
		Sources: map[string]WorkflowInputSource{
			"token": {WinnerTaskID: 2, LoserTaskIDs: []int{1}},
			"build": {WinnerTaskID: 1},
		},
	}

	lines := WorkflowInputLogLines(resolution)
	require.NotEmpty(t, lines)

	text := strings.Join(lines, "\n")
	assert.NotContains(t, text, "super-secret-value", "sensitive values must not reach the ordinary log")
	assert.NotContains(t, text, "1.2.3", "ordinary values are not printed either, only their source")
	assert.Contains(t, text, "[sensitive]")
	assert.Contains(t, text, "task #2")
	assert.Contains(t, text, "also produced it")
}

func TestWorkflowInputLogLines_Empty(t *testing.T) {
	assert.Nil(t, WorkflowInputLogLines(WorkflowInputResolution{}))
}

func TestLocalExecutor_WorkflowInputsBecomeExtraVars(t *testing.T) {
	setupExecutorConfig(t)

	exec := &LocalExecutor{
		Environment: db.Environment{JSON: `{"static_var":"static"}`},
		WorkflowInputs: map[string]any{
			"build_version": "1.2.3",
			"replicas":      float64(3),
		},
	}

	vars, err := exec.getEnvironmentExtraVars("admin", nil)
	require.NoError(t, err)
	assert.Equal(t, "1.2.3", vars["build_version"])
	assert.Equal(t, float64(3), vars["replicas"])
	assert.Equal(t, "static", vars["static_var"])
	assert.Contains(t, vars, "semaphore_vars")
}

func TestLocalExecutor_WorkflowInputsLoseToSurveySecretAndEnvTargetDropped(t *testing.T) {
	setupExecutorConfig(t)

	exec := &LocalExecutor{
		Template: db.Template{
			SurveyVars: []db.SurveyVar{
				{Name: "token", Type: db.SurveyVarSecret},
				{Name: "ONLY_ENV", Target: db.SurveyVarTargetEnv},
			},
		},
		Environment: db.Environment{JSON: `{}`},
		Secret:      `{"token":"real-secret"}`,
		WorkflowInputs: map[string]any{
			"token":    "upstream-cannot-clobber",
			"ONLY_ENV": "upstream-env-target",
		},
	}

	vars, err := exec.getEnvironmentExtraVars("admin", nil)
	require.NoError(t, err)
	assert.Equal(t, "real-secret", vars["token"], "a survey secret always wins over an upstream output of the same name")
	assert.NotContains(t, vars, "ONLY_ENV", "env-target survey vars stay out of extra vars")
}

func TestLocalExecutor_StandaloneTaskBehaviourUnchanged(t *testing.T) {
	setupExecutorConfig(t)

	exec := &LocalExecutor{
		Environment: db.Environment{JSON: `{"a":"b"}`},
	}

	vars, err := exec.getEnvironmentExtraVars("admin", nil)
	require.NoError(t, err)
	assert.Equal(t, "b", vars["a"])
	assert.Len(t, vars, 2) // a + semaphore_vars, nothing injected
}

func TestLocalExecutor_ShellArgsCarryWorkflowInputs(t *testing.T) {
	setupExecutorConfig(t)

	exec := &LocalExecutor{
		Template:    db.Template{Type: db.TemplateTask, Playbook: "deploy.sh"},
		Environment: db.Environment{JSON: `{}`},
		WorkflowInputs: map[string]any{
			"build_version": "v-9.9.9",
		},
	}

	args, err := exec.getShellArgs("admin", nil)
	require.NoError(t, err)
	assert.Contains(t, args, "build_version=v-9.9.9")
}

func ptr(s string) *string { return &s }
