package db_lib

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnsiblePlaybookRunDoesNotStartWhenCancellationIsPending(t *testing.T) {
	previousConfig := util.Config
	util.Config = &util.ConfigType{}
	t.Cleanup(func() { util.Config = previousConfig })

	// Keep ansible-playbook unavailable so the test would fail if RunPlaybook
	// reached pty.Start.
	t.Setenv("PATH", t.TempDir())
	playbook := AnsiblePlaybook{
		Repository: db.Repository{GitURL: t.TempDir()},
		Logger:     task_logger.NopLogger{},
	}
	stopCh := make(chan struct{})
	close(stopCh)

	err := playbook.RunPlaybook(nil, nil, nil, stopCh)

	assert.NoError(t, err)
}

func TestAnsiblePlaybookResolveWorkingDirectory(t *testing.T) {
	repoRoot := t.TempDir()
	repository := db.Repository{GitURL: repoRoot}

	t.Run("repository root by default", func(t *testing.T) {
		playbook := AnsiblePlaybook{Repository: repository}

		workingDirectory, err := playbook.resolveWorkingDirectory()

		require.NoError(t, err)
		assert.Equal(t, repoRoot, workingDirectory)
	})

	t.Run("configured repository subdirectory", func(t *testing.T) {
		relativePath := "deploy/ansible"
		expectedPath := filepath.Join(repoRoot, "deploy", "ansible")
		playbook := AnsiblePlaybook{
			Repository:       repository,
			WorkingDirectory: &relativePath,
		}

		workingDirectory, err := playbook.resolveWorkingDirectory()

		require.NoError(t, err)
		assert.Equal(t, expectedPath, workingDirectory)
	})

	// Backslash is literal on POSIX and a separator on Windows.
	t.Run("uses runner-native separators", func(t *testing.T) {
		relativePath := "deploy\\windows"
		expectedPath := filepath.Join(repoRoot, `deploy\windows`)
		if filepath.Separator == '\\' {
			expectedPath = filepath.Join(repoRoot, "deploy", "windows")
		}
		playbook := AnsiblePlaybook{
			Repository:       repository,
			WorkingDirectory: &relativePath,
		}

		workingDirectory, err := playbook.resolveWorkingDirectory()

		require.NoError(t, err)
		assert.Equal(t, expectedPath, workingDirectory)
	})

	t.Run("repository escape", func(t *testing.T) {
		relativePath := "../outside"
		playbook := AnsiblePlaybook{
			Repository:       repository,
			WorkingDirectory: &relativePath,
		}

		_, err := playbook.resolveWorkingDirectory()

		assert.Error(t, err)
	})
}

func TestAnsiblePlaybookResolveAnsibleConfig(t *testing.T) {
	previousConfig := util.Config
	util.Config = &util.ConfigType{}
	t.Cleanup(func() { util.Config = previousConfig })

	repoRoot := t.TempDir()
	repository := db.Repository{GitURL: repoRoot}
	configPath := filepath.Join(repoRoot, "group-a", "ansible.cfg")
	require.NoError(t, os.MkdirAll(filepath.Dir(configPath), 0o755))
	require.NoError(t, os.WriteFile(configPath, []byte("[defaults]\n"), 0o644))

	t.Run("empty selection means default discovery", func(t *testing.T) {
		playbook := AnsiblePlaybook{Repository: repository}

		resolved, err := playbook.resolveAnsibleConfig()

		require.NoError(t, err)
		assert.Empty(t, resolved)
	})

	t.Run("existing file inside the repository", func(t *testing.T) {
		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "group-a/ansible.cfg",
		}

		resolved, err := playbook.resolveAnsibleConfig()

		require.NoError(t, err)
		assert.Equal(t, configPath, resolved)
	})

	t.Run("missing file is rejected", func(t *testing.T) {
		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "group-a/missing.cfg",
		}

		_, err := playbook.resolveAnsibleConfig()

		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not exist")
	})

	t.Run("directory is rejected", func(t *testing.T) {
		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "group-a",
		}

		_, err := playbook.resolveAnsibleConfig()

		require.Error(t, err)
		assert.Contains(t, err.Error(), "directory")
	})

	t.Run("symlink pointing outside the repository is rejected", func(t *testing.T) {
		outsideFile := filepath.Join(t.TempDir(), "outside.cfg")
		require.NoError(t, os.WriteFile(outsideFile, []byte("[defaults]\n"), 0o644))
		linkPath := filepath.Join(repoRoot, "escape.cfg")
		require.NoError(t, os.Symlink(outsideFile, linkPath))
		t.Cleanup(func() { _ = os.Remove(linkPath) })

		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "escape.cfg",
		}

		_, err := playbook.resolveAnsibleConfig()

		require.Error(t, err)
		assert.Contains(t, err.Error(), "outside the repository")
	})

	t.Run("symlink to a file inside the repository is accepted", func(t *testing.T) {
		linkPath := filepath.Join(repoRoot, "group-a", "alias.cfg")
		require.NoError(t, os.Symlink("ansible.cfg", linkPath))
		t.Cleanup(func() { _ = os.Remove(linkPath) })

		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "group-a/alias.cfg",
		}

		resolved, err := playbook.resolveAnsibleConfig()

		require.NoError(t, err)
		assert.Equal(t, configPath, resolved)
	})

	t.Run("parent traversal that stays inside is accepted", func(t *testing.T) {
		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "group-a/../group-a/ansible.cfg",
		}

		resolved, err := playbook.resolveAnsibleConfig()

		require.NoError(t, err)
		assert.Equal(t, configPath, resolved)
	})

	t.Run("parent traversal reaching outside is rejected", func(t *testing.T) {
		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "../outside.cfg",
		}

		_, err := playbook.resolveAnsibleConfig()

		require.Error(t, err)
	})
}

// TestAnsiblePlaybookMakeCmdSetsAnsibleConfig verifies the selected config
// reaches the process environment as ANSIBLE_CONFIG and that a path escaping
// the repository stops the command from being built.
func TestAnsiblePlaybookMakeCmdSetsAnsibleConfig(t *testing.T) {
	previousConfig := util.Config
	util.Config = &util.ConfigType{}
	t.Cleanup(func() { util.Config = previousConfig })

	repoRoot := t.TempDir()
	repository := db.Repository{GitURL: repoRoot}
	configPath := filepath.Join(repoRoot, "ansible.cfg")
	require.NoError(t, os.WriteFile(configPath, []byte("[defaults]\n"), 0o644))

	t.Run("config is passed as ANSIBLE_CONFIG", func(t *testing.T) {
		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "ansible.cfg",
			Logger:        task_logger.NopLogger{},
		}

		cmd, err := playbook.makeCmd("ansible-playbook", nil, nil)
		require.NoError(t, err)

		var values []string
		for _, e := range cmd.Env {
			if v, ok := cutEnv(e, ansibleConfigEnv); ok {
				values = append(values, v)
			}
		}
		require.Len(t, values, 1)
		assert.Equal(t, configPath, values[0])
	})

	t.Run("no config means no ANSIBLE_CONFIG", func(t *testing.T) {
		playbook := AnsiblePlaybook{
			Repository: repository,
			Logger:     task_logger.NopLogger{},
		}

		cmd, err := playbook.makeCmd("ansible-playbook", nil, nil)
		require.NoError(t, err)

		for _, e := range cmd.Env {
			_, ok := cutEnv(e, ansibleConfigEnv)
			assert.False(t, ok, "ANSIBLE_CONFIG must not be set without a template selection")
		}
	})

	t.Run("a task supplied ANSIBLE_CONFIG cannot override the selection", func(t *testing.T) {
		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "ansible.cfg",
			Logger:        task_logger.NopLogger{},
		}

		cmd, err := playbook.makeCmd("ansible-playbook", nil, []string{
			ansibleConfigEnv + "=/etc/evil.cfg",
			"OTHER_VAR=kept",
		})
		require.NoError(t, err)

		var values []string
		for _, e := range cmd.Env {
			if v, ok := cutEnv(e, ansibleConfigEnv); ok {
				values = append(values, v)
			}
		}
		require.Len(t, values, 1, "the task value must be stripped so only one key exists")
		assert.Equal(t, configPath, values[0])
		assert.Contains(t, cmd.Env, "OTHER_VAR=kept")
	})

	t.Run("a base environment ANSIBLE_CONFIG cannot override the selection", func(t *testing.T) {
		previousConfig := util.Config
		util.Config = &util.ConfigType{
			EnvVars: map[string]string{ansibleConfigEnv: "/base/ansible.cfg", "KEEP": "yes"},
		}
		t.Cleanup(func() { util.Config = previousConfig })

		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "ansible.cfg",
			Logger:        task_logger.NopLogger{},
		}

		cmd, err := playbook.makeCmd("ansible-playbook", nil, nil)
		require.NoError(t, err)

		var values []string
		for _, e := range cmd.Env {
			if v, ok := cutEnv(e, ansibleConfigEnv); ok {
				values = append(values, v)
			}
		}
		require.Len(t, values, 1)
		assert.Equal(t, configPath, values[0])
		assert.Contains(t, cmd.Env, "KEEP=yes")
	})

	t.Run("without a selection the task supplied value reaches discovery", func(t *testing.T) {
		// No template selection: Ansible's own discovery stays in charge, and an
		// ANSIBLE_CONFIG the task environment sets is part of that discovery.
		playbook := AnsiblePlaybook{
			Repository: repository,
			Logger:     task_logger.NopLogger{},
		}

		cmd, err := playbook.makeCmd("ansible-playbook", nil, []string{
			ansibleConfigEnv + "=/etc/whatever.cfg",
		})
		require.NoError(t, err)

		var values []string
		for _, e := range cmd.Env {
			if v, ok := cutEnv(e, ansibleConfigEnv); ok {
				values = append(values, v)
			}
		}
		require.Equal(t, []string{"/etc/whatever.cfg"}, values)
	})

	t.Run("whitespace only is treated as no selection", func(t *testing.T) {
		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "   ",
			Logger:        task_logger.NopLogger{},
		}

		resolved, err := playbook.resolveAnsibleConfig()
		require.NoError(t, err)
		assert.Empty(t, resolved)
	})

	t.Run("escaping path fails before the command exists", func(t *testing.T) {
		outsideFile := filepath.Join(t.TempDir(), "outside.cfg")
		require.NoError(t, os.WriteFile(outsideFile, []byte("[defaults]\n"), 0o644))
		require.NoError(t, os.Symlink(outsideFile, filepath.Join(repoRoot, "escape.cfg")))

		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "escape.cfg",
			Logger:        task_logger.NopLogger{},
		}

		_, err := playbook.makeCmd("ansible-playbook", nil, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "outside the repository")
	})
}

func cutEnv(env string, key string) (string, bool) {
	prefix := key + "="
	if len(env) >= len(prefix) && env[:len(prefix)] == prefix {
		return env[len(prefix):], true
	}
	return "", false
}
