package db_lib

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requireAnsiblePlaybook skips the test unless a real ansible-playbook is on
// PATH. The suite verifies the parameters Semaphore hands Ansible, so a fake or
// a missing binary would prove nothing.
func requireAnsiblePlaybook(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-playbook is not available")
	}
}

// TestAnsiblePlaybookAnsibleConfigEndToEnd drives the real ansible-playbook the
// way a task does. Two mutually exclusive ansible.cfg files live in one
// repository checkout; each sets a different remote_user, which the playbook
// prints. The test proves that:
//
//   - the template's selection reaches the process as ANSIBLE_CONFIG and Ansible
//     really loads that file rather than discovering another one;
//   - switching the template switches the effective configuration;
//   - a symbolic link escaping the repository is rejected before any run;
//   - nothing about the configuration path is written to the log.
func TestAnsiblePlaybookAnsibleConfigEndToEnd(t *testing.T) {
	requireAnsiblePlaybook(t)

	previousConfig := util.Config
	// project_home makes the task HOME a writable directory under TmpPath, so
	// ansible never falls back to "/.ansible" the way an empty HomeDirMode would.
	util.Config = &util.ConfigType{TmpPath: t.TempDir(), HomeDirMode: util.HomeDirModeProjectHome}
	t.Cleanup(func() { util.Config = previousConfig })

	repoRoot := t.TempDir()

	// Two mutually exclusive configurations: one remote_user each, and each
	// writes its own marker so a run can be attributed to exactly one config.
	require.NoError(t, os.MkdirAll(filepath.Join(repoRoot, "env-a"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(repoRoot, "env-b"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "env-a", "ansible.cfg"), []byte(
		"[defaults]\nremote_user = user_a\nhost_key_checking = False\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "env-b", "ansible.cfg"), []byte(
		"[defaults]\nremote_user = user_b\nhost_key_checking = False\n"), 0o644))

	// A root-level ansible.cfg is what Ansible's own discovery would pick when
	// ANSIBLE_CONFIG is unset. It must lose against the explicit selection.
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "ansible.cfg"), []byte(
		"[defaults]\nremote_user = discovered_user\nhost_key_checking = False\n"), 0o644))

	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "site.yml"), []byte(`---
- name: report the effective configuration
  hosts: localhost
  gather_facts: false
  tasks:
    - name: print the remote user of the loaded ansible.cfg
      ansible.builtin.debug:
        msg: "EFFECTIVE_REMOTE_USER={{ ansible_remote_user | default(lookup('env', 'USER')) }}"
`), 0o644))

	repository := db.Repository{GitURL: repoRoot}
	logger := &capturingLogger{}

	runPlaybook := func(t *testing.T, configSelection string) (string, error) {
		t.Helper()

		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: configSelection,
			Logger:        logger,
		}

		args := []string{"-i", "localhost,", "-c", "local", "site.yml"}
		err := playbook.RunPlaybook(args, nil, nil, make(chan struct{}))

		// The pty output is consumed by the logger; ask ansible-config directly
		// for the effective value using the exact command builder under test.
		cmd, buildErr := playbook.makeCmd("ansible-config", []string{"dump", "--only-changed", "--format=json"}, nil)
		require.NoError(t, buildErr)
		out, dumpErr := cmd.Output()
		require.NoError(t, dumpErr, "ansible-config dump failed: %s", string(out))
		return string(out), err
	}

	t.Run("each template selection loads its own config", func(t *testing.T) {
		cases := []struct {
			name      string
			selection string
			wantUser  string
		}{
			{"config A", "env-a/ansible.cfg", "user_a"},
			{"config B", "env-b/ansible.cfg", "user_b"},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dump, runErr := runPlaybook(t, tc.selection)
				require.NoError(t, runErr)
				// CONFIG_FILE proves which file Ansible loaded, DEFAULT_REMOTE_USER
				// proves it applied the settings of that file and not another one.
				assert.Contains(t, dump, `"value": "`+filepath.Join(repoRoot, tc.selection)+`"`)
				assert.Contains(t, dump, `"name": "DEFAULT_REMOTE_USER",
        "origin": "`+filepath.Join(repoRoot, tc.selection)+`",
        "value": "`+tc.wantUser+`"`)
				assert.NotContains(t, dump, "discovered_user")
			})
		}
	})

	t.Run("no selection keeps Ansible discovery", func(t *testing.T) {
		dump, runErr := runPlaybook(t, "")
		require.NoError(t, runErr)
		assert.Contains(t, dump, `"value": "`+filepath.Join(repoRoot, "ansible.cfg")+`"`)
		assert.Contains(t, dump, `"value": "discovered_user"`)
	})

	t.Run("without a selection a task supplied ANSIBLE_CONFIG still works", func(t *testing.T) {
		// Existing discovery behaviour: no template selection means the task
		// environment keeps every say, including ANSIBLE_CONFIG.
		playbook := AnsiblePlaybook{Repository: repository, Logger: logger}
		cmd, err := playbook.makeCmd("ansible-config",
			[]string{"dump", "--only-changed", "--format=json"},
			[]string{ansibleConfigEnv + "=" + filepath.Join(repoRoot, "env-b", "ansible.cfg")})
		require.NoError(t, err)
		out, err := cmd.Output()
		require.NoError(t, err)

		assert.Contains(t, string(out), `"value": "user_b"`)
	})

	t.Run("a task supplied ANSIBLE_CONFIG cannot replace the selection", func(t *testing.T) {
		// An outside file the task environment would like Ansible to load.
		outside := filepath.Join(t.TempDir(), "task.cfg")
		require.NoError(t, os.WriteFile(outside, []byte(
			"[defaults]\nremote_user = task_override\n"), 0o644))

		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "env-a/ansible.cfg",
			Logger:        logger,
		}
		cmd, err := playbook.makeCmd("ansible-config",
			[]string{"dump", "--only-changed", "--format=json"},
			[]string{ansibleConfigEnv + "=" + outside})
		require.NoError(t, err)
		out, err := cmd.Output()
		require.NoError(t, err)

		dump := string(out)
		assert.Contains(t, dump, filepath.Join(repoRoot, "env-a", "ansible.cfg"))
		assert.Contains(t, dump, `"value": "user_a"`)
		assert.NotContains(t, dump, "task_override")
		assert.NotContains(t, dump, outside)
	})

	t.Run("symlink escape is rejected before the run", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "outside.cfg")
		require.NoError(t, os.WriteFile(outside, []byte(
			"[defaults]\nremote_user = attacker\n"), 0o644))
		link := filepath.Join(repoRoot, "escape.cfg")
		require.NoError(t, os.Symlink(outside, link))
		t.Cleanup(func() { _ = os.Remove(link) })

		playbook := AnsiblePlaybook{
			Repository:    repository,
			AnsibleConfig: "escape.cfg",
			Logger:        logger,
		}

		_, err := playbook.makeCmd("ansible-playbook", nil, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "outside the repository")

		err = playbook.RunPlaybook([]string{"site.yml"}, nil, nil, make(chan struct{}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "outside the repository")
	})

	t.Run("absolute and parent paths are rejected", func(t *testing.T) {
		for _, selection := range []string{"/etc/ansible.cfg", "../ansible.cfg"} {
			playbook := AnsiblePlaybook{
				Repository:    repository,
				AnsibleConfig: selection,
				Logger:        logger,
			}

			_, err := playbook.makeCmd("ansible-playbook", nil, nil)
			require.Error(t, err, "selection %q must be rejected", selection)
			assert.False(t, strings.Contains(err.Error(), repoRoot),
				"the error must not leak the server-side checkout path")
		}
	})

	t.Run("the configuration path never reaches the task log", func(t *testing.T) {
		_, runErr := runPlaybook(t, "env-a/ansible.cfg")
		require.NoError(t, runErr)

		logText := strings.Join(logger.lines, "\n")
		assert.NotContains(t, logText, "ANSIBLE_CONFIG")
		assert.NotContains(t, logText, filepath.Join(repoRoot, "env-a", "ansible.cfg"))
	})
}

// capturingLogger records what the task log would show. It embeds NopLogger so
// only the two methods the test cares about are implemented.
type capturingLogger struct {
	task_logger.NopLogger
	lines []string
}

func (l *capturingLogger) Log(msg string) {
	l.lines = append(l.lines, msg)
}

// LogCmd mirrors the production loggers: the process streams become log lines,
// cmd.Env (where ANSIBLE_CONFIG lives) is never read.
func (l *capturingLogger) LogCmd(cmd *exec.Cmd) func() {
	r, w, err := os.Pipe()
	if err != nil {
		return func() {}
	}
	cmd.Stdout = w
	cmd.Stderr = w

	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			n, readErr := r.Read(buf)
			if n > 0 {
				l.Log(string(buf[:n]))
			}
			if readErr != nil {
				return
			}
		}
	}()

	return func() {
		_ = w.Close()
		<-done
		_ = r.Close()
	}
}
