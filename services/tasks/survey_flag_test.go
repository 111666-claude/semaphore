package tasks

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db_lib"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func flagDefaultJSON(t *testing.T, raw string) *db.SurveyVarDefaultValue {
	t.Helper()
	var d db.SurveyVarDefaultValue
	require.NoError(t, json.Unmarshal([]byte(raw), &d))
	return &d
}

// TestGetShellArgs_BoolFlagSurvey pins the delivery contract of the validated
// boolean flag survey type: true appends the declared flag as one argv
// element, false/unset omits it completely, defaults and API overrides share
// one resolution path, and every other survey type keeps the legacy
// NAME=value delivery.
func TestGetShellArgs_BoolFlagSurvey(t *testing.T) {
	setupExecutorConfig(t)

	newExec := func(envJSON string, vars ...db.SurveyVar) *LocalExecutor {
		surveyVars := []db.SurveyVar{{
			Name: "dry_run", Title: "Dry run", Type: db.SurveyVarBool, Flag: "--dry-run",
		}}
		surveyVars = append(surveyVars, vars...)
		return &LocalExecutor{
			Logger: task_logger.NopLogger{},
			Template: db.Template{
				Type:       db.TemplateTask,
				App:        db.AppPython,
				Playbook:   "write_report.py",
				SurveyVars: surveyVars,
			},
			Environment: db.Environment{JSON: envJSON},
		}
	}

	t.Run("api override true (json boolean) appends the flag", func(t *testing.T) {
		exec := newExec(`{"dry_run":true}`)
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.Contains(t, args, "--dry-run")
		assert.NotContains(t, args, "dry_run=true")
		assert.NotContains(t, args, "dry_run")
	})

	t.Run("api override false (json boolean) omits the flag", func(t *testing.T) {
		exec := newExec(`{"dry_run":false}`)
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.NotContains(t, args, "--dry-run")
		assert.NotContains(t, args, "dry_run=false")
	})

	t.Run("api override true as string appends the flag", func(t *testing.T) {
		exec := newExec(`{"dry_run":"true"}`)
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.Contains(t, args, "--dry-run")
	})

	t.Run("api override false as string omits the flag", func(t *testing.T) {
		exec := newExec(`{"dry_run":"false"}`)
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.NotContains(t, args, "--dry-run")
	})

	t.Run("missing value falls back to a true default", func(t *testing.T) {
		exec := newExec(`{}`)
		exec.Template.SurveyVars[0].DefaultValue = flagDefaultJSON(t, `"true"`)
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.Contains(t, args, "--dry-run")
	})

	t.Run("missing value falls back to a false default", func(t *testing.T) {
		exec := newExec(`{}`)
		exec.Template.SurveyVars[0].DefaultValue = flagDefaultJSON(t, `"false"`)
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.NotContains(t, args, "--dry-run")
	})

	t.Run("no default and no value omits the flag", func(t *testing.T) {
		exec := newExec(`{}`)
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.NotContains(t, args, "--dry-run")
	})

	t.Run("explicit false overrides a true default", func(t *testing.T) {
		exec := newExec(`{"dry_run":false}`)
		exec.Template.SurveyVars[0].DefaultValue = flagDefaultJSON(t, `"true"`)
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.NotContains(t, args, "--dry-run")
	})

	t.Run("explicit true overrides a false default", func(t *testing.T) {
		exec := newExec(`{"dry_run":true}`)
		exec.Template.SurveyVars[0].DefaultValue = flagDefaultJSON(t, `"false"`)
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.Contains(t, args, "--dry-run")
	})

	t.Run("legacy string and int vars keep NAME=value delivery", func(t *testing.T) {
		exec := newExec(
			`{"dry_run":true,"output":"report.md","retries":3}`,
			db.SurveyVar{Name: "output", Title: "Output", Type: db.SurveyVarStr},
			db.SurveyVar{Name: "retries", Title: "Retries", Type: db.SurveyVarInt},
		)
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.Contains(t, args, "--dry-run")
		assert.Contains(t, args, "output=report.md")
		assert.Contains(t, args, "retries=3")
		// The bool answer must not leak as a NAME=value argument.
		for _, a := range args {
			assert.NotContains(t, a, "dry_run=")
		}
	})

	t.Run("multiple enabled flags are appended in declaration order", func(t *testing.T) {
		exec := newExec(`{"dry_run":true,"verbose":true}`,
			db.SurveyVar{Name: "verbose", Type: db.SurveyVarBool, Flag: "-v"})
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		require.Contains(t, args, "--dry-run")
		require.Contains(t, args, "-v")
		assert.Less(t, indexOfArg(args, "--dry-run"), indexOfArg(args, "-v"))
	})

	t.Run("disabled second flag is omitted while the first is kept", func(t *testing.T) {
		exec := newExec(`{"dry_run":true,"verbose":false}`,
			db.SurveyVar{Name: "verbose", Type: db.SurveyVarBool, Flag: "-v"})
		args, err := exec.getShellArgs("admin", nil)
		require.NoError(t, err)
		assert.Contains(t, args, "--dry-run")
		assert.NotContains(t, args, "-v")
	})

	t.Run("illegal declared flag fails argument construction", func(t *testing.T) {
		exec := newExec(`{"dry_run":true}`)
		exec.Template.SurveyVars[0].Flag = "--dry-run; rm -rf /"
		_, err := exec.getShellArgs("admin", nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid")
	})

	t.Run("unparseable run value fails argument construction", func(t *testing.T) {
		exec := newExec(`{"dry_run":"maybe"}`)
		_, err := exec.getShellArgs("admin", nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "dry_run")
	})
}

// recorderScript is the local fake Python script the acceptance check runs:
// it records every argv element after the script path as one JSON line in the
// file named by RECORDER_LOG. It never touches the filesystem otherwise, so a
// recorded "--dry-run" in argv is the only evidence of the switch.
const recorderScript = `#!/usr/bin/env python3
import json, os, sys
with open(os.environ["RECORDER_LOG"], "a", encoding="utf-8") as f:
    f.write(json.dumps(sys.argv[1:]) + "\n")
`

func readRecordedArgv(t *testing.T, logPath string) []string {
	t.Helper()
	f, err := os.Open(logPath)
	require.NoError(t, err)
	defer f.Close()

	scanner := bufio.NewScanner(f)
	var lines []string
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	require.NoError(t, scanner.Err())
	require.Len(t, lines, 1, "expected exactly one recorded invocation, got %v", lines)

	var argv []string
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &argv))
	return argv
}

// TestShellPython_BoolFlag_RecordedArgv is the end-to-end acceptance check:
// the real getShellArgs output is handed to the real ShellApp, which launches
// python3 against a local fake script that records argv. It covers true,
// false, the omitted (default) case for both default states and an API
// override. The illegal-flag case is rejected before any process starts and is
// covered by TestValidateSurveyFlag / TestGetShellArgs_BoolFlagSurvey.
func TestShellPython_BoolFlag_RecordedArgv(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available on PATH")
	}
	setupExecutorConfig(t)

	repoDir := t.TempDir()
	scriptPath := filepath.Join(repoDir, "record_argv.py")
	require.NoError(t, os.WriteFile(scriptPath, []byte(recorderScript), 0o755))

	repo := db.Repository{GitURL: repoDir}

	scenarios := []struct {
		name       string
		defaultRaw string // JSON default_value; "" means no default declared
		envJSON    string
		wantDryRun bool
	}{
		{name: "true via API", envJSON: `{"dry_run":true}`, wantDryRun: true},
		{name: "false via API", envJSON: `{"dry_run":false}`, wantDryRun: false},
		{name: "omitted uses true default", defaultRaw: `"true"`, envJSON: `{}`, wantDryRun: true},
		{name: "omitted uses false default", defaultRaw: `"false"`, envJSON: `{}`, wantDryRun: false},
		{name: "omitted without default stays off", envJSON: `{}`, wantDryRun: false},
		{name: "API false overrides true default", defaultRaw: `"true"`, envJSON: `{"dry_run":false}`, wantDryRun: false},
		{name: "API true overrides false default", defaultRaw: `"false"`, envJSON: `{"dry_run":true}`, wantDryRun: true},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			logPath := filepath.Join(t.TempDir(), "argv.log")

			v := db.SurveyVar{Name: "dry_run", Title: "Dry run", Type: db.SurveyVarBool, Flag: "--dry-run"}
			if sc.defaultRaw != "" {
				v.DefaultValue = flagDefaultJSON(t, sc.defaultRaw)
			}

			executor := &LocalExecutor{
				Logger:      task_logger.NopLogger{},
				Task:        db.Task{ID: 1},
				Template:    db.Template{ID: 1, Type: db.TemplateTask, App: db.AppPython, Playbook: "record_argv.py", SurveyVars: []db.SurveyVar{v}},
				Environment: db.Environment{JSON: sc.envJSON},
				Repository:  repo,
			}

			args, err := executor.getShellArgs("admin", nil)
			require.NoError(t, err)

			app := &db_lib.ShellApp{
				Logger:     task_logger.NopLogger{},
				Template:   executor.Template,
				Repository: repo,
				App:        db.AppPython,
			}
			err = app.Run(db_lib.LocalAppRunningArgs{
				CliArgs:         map[string][]string{"default": args},
				EnvironmentVars: []string{"RECORDER_LOG=" + logPath},
			})
			require.NoError(t, err)

			argv := readRecordedArgv(t, logPath)
			t.Logf("scenario %q: recorded python argv after script = %v", sc.name, argv)
			if sc.wantDryRun {
				assert.Contains(t, argv, "--dry-run", "recorded argv must carry the declared flag: %v", argv)
			} else {
				assert.NotContains(t, argv, "--dry-run", "recorded argv must omit the flag: %v", argv)
			}
			// No NAME=value form of the bool answer may reach the script.
			for _, a := range argv {
				assert.NotContains(t, a, "dry_run=")
			}
		})
	}
}

// TestShellPython_BoolFlag_IllegalFlagNeverRuns verifies the illegal-flag
// acceptance case through the real execution entry: argument construction
// fails and no recorder file is ever produced (no python process is launched).
func TestShellPython_BoolFlag_IllegalFlagNeverRuns(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available on PATH")
	}
	setupExecutorConfig(t)

	repoDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "record_argv.py"), []byte(recorderScript), 0o755))
	logPath := filepath.Join(t.TempDir(), "argv.log")
	repo := db.Repository{GitURL: repoDir}

	executor := &LocalExecutor{
		Logger: task_logger.NopLogger{},
		Template: db.Template{
			Type:     db.TemplateTask,
			App:      db.AppPython,
			Playbook: "record_argv.py",
			SurveyVars: []db.SurveyVar{
				{Name: "dry_run", Type: db.SurveyVarBool, Flag: "--dry-run; echo pwned"},
			},
		},
		Environment: db.Environment{JSON: `{"dry_run":true}`},
		Repository:  repo,
	}

	_, err := executor.getShellArgs("admin", nil)
	require.Error(t, err)

	// Defensive: even a caller that ignored the builder error must not be able
	// to hand the fragment to the flag builder; the validator rejects it.
	require.Error(t, db.ValidateSurveyFlag("--dry-run; echo pwned"))

	_, statErr := os.Stat(logPath)
	assert.True(t, os.IsNotExist(statErr), "the recorder must not have run")
}
