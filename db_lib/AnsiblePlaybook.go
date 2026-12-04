package db_lib

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/creack/pty"
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/util"
)

type AnsiblePlaybook struct {
	TemplateID       int
	WorkingDirectory *string
	// AnsibleConfig is the repository-relative path of the ansible.cfg the
	// template selected. Empty leaves Ansible's own configuration discovery in
	// place. It is resolved against the actual checkout (with a symlink check)
	// before every run, so a value that reaches outside the repository fails
	// the task instead of pointing ANSIBLE_CONFIG at a host file.
	AnsibleConfig string
	Repository    db.Repository
	Logger        task_logger.Logger
}

// ansibleConfigEnv is the environment variable Ansible reads for an explicit
// configuration file path. Kept as a constant because the same name is set,
// tested and must stay out of logs.
const ansibleConfigEnv = "ANSIBLE_CONFIG"

func (p AnsiblePlaybook) makeCmd(command string, args []string, environmentVars []string) (*exec.Cmd, error) {
	cmdDir, err := p.resolveWorkingDirectory()
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(command, args...) //nolint:gosec
	cmd.Dir = cmdDir

	cmd.Env = append(cmd.Env, "PYTHONUNBUFFERED=1")
	cmd.Env = append(cmd.Env, "ANSIBLE_FORCE_COLOR=True")
	cmd.Env = append(cmd.Env, "ANSIBLE_HOST_KEY_CHECKING=False")
	//cmd.Env = append(cmd.Env, "ANSIBLE_SSH_ARGS=-o UserKnownHostsFile=/dev/null")
	cmd.Env = append(cmd.Env, BaseEnvironmentVars()...)
	cmd.Env = append(cmd.Env, fmt.Sprintf("HOME=%s", GetHomeDir(p.Repository, p.TemplateID)))
	cmd.Env = append(cmd.Env, fmt.Sprintf("PWD=%s", cmd.Dir))

	if util.Config.HomeDirMode == util.HomeDirModeTemplateDir {
		cmd.Env = append(cmd.Env, fmt.Sprintf("ANSIBLE_HOME=%s", path.Join(p.Repository.GetHomePath(p.TemplateID), ".ansible")))
	}

	// A template selection is authoritative: every ANSIBLE_CONFIG the task
	// supplies (variable groups, forwarded env) is stripped first, because a
	// duplicate key has platform-dependent precedence — Python/Ansible and
	// Windows os/exec take the last value, C the first — so ordering alone can
	// not protect it. The single validated file then replaces discovery.
	//
	// With no template selection the task's environment is passed through
	// untouched: an ANSIBLE_CONFIG set by a variable group is part of Ansible's
	// existing discovery, which must keep working exactly as before.
	configPath, err := p.resolveAnsibleConfig()
	if err != nil {
		return nil, err
	}
	if configPath != "" {
		// Strip ANSIBLE_CONFIG from every source already assembled — the base
		// environment (config env_vars / forwarded vars) as well as the task's
		// own — so the validated file is the single value. A duplicate key has
		// platform-dependent precedence, see the comment above.
		cmd.Env = slices.DeleteFunc(cmd.Env, func(v string) bool {
			return strings.HasPrefix(v, ansibleConfigEnv+"=")
		})
		environmentVars = slices.DeleteFunc(slices.Clone(environmentVars), func(v string) bool {
			return strings.HasPrefix(v, ansibleConfigEnv+"=")
		})
		cmd.Env = append(cmd.Env, ansibleConfigEnv+"="+configPath)
	}

	cmd.Env = append(cmd.Env, environmentVars...)

	cmd.SysProcAttr = appSysProcAttr()

	return cmd, nil
}

func (p AnsiblePlaybook) resolveWorkingDirectory() (string, error) {
	repoRoot := p.Repository.GetFullPath(p.TemplateID)
	if p.WorkingDirectory == nil {
		return repoRoot, nil
	}

	wd := filepath.Join(repoRoot, *p.WorkingDirectory)
	relPath, err := filepath.Rel(repoRoot, wd)
	if err != nil {
		return "", fmt.Errorf("resolve working directory relative to repository: %w", err)
	}
	if !filepath.IsLocal(relPath) {
		return "", fmt.Errorf("working directory %q is outside repository %q", wd, repoRoot)
	}

	return wd, nil
}

// resolveAnsibleConfig turns the template's repository-relative ansible.cfg
// path into the absolute path ANSIBLE_CONFIG needs. It returns "" when the
// template selected no config, so Ansible's own discovery stays untouched.
//
// The check runs against the actual checkout, right before the command starts:
// the lexical check at template save time cannot see symbolic links, and the
// checkout may have changed since. Both the repository root and the target are
// evaluated with EvalSymlinks, so a link (or a link in a parent directory) that
// leads out of the repository is rejected. A missing file is rejected as well:
// ANSIBLE_CONFIG pointing at nothing would make Ansible fail with an error of
// its own, far away from the template field that caused it.
//
// The returned path is an environment value only. Callers must never log it.
func (p AnsiblePlaybook) resolveAnsibleConfig() (string, error) {
	// A whitespace-only value is treated as "no selection": the lexical
	// validation rejects it for new templates, but a row written before that
	// must keep Ansible's discovery instead of failing every run.
	if strings.TrimSpace(p.AnsibleConfig) == "" {
		return "", nil
	}

	repoRoot := p.Repository.GetFullPath(p.TemplateID)

	realRoot, err := filepath.EvalSymlinks(repoRoot)
	if err != nil {
		return "", fmt.Errorf("resolve ansible config %q: repository checkout is not accessible: %w", p.AnsibleConfig, err)
	}

	target := filepath.Join(realRoot, filepath.FromSlash(p.AnsibleConfig))

	info, err := os.Stat(target)
	if err != nil {
		return "", fmt.Errorf("ansible config %q does not exist in the repository", p.AnsibleConfig)
	}
	if info.IsDir() {
		return "", fmt.Errorf("ansible config %q is a directory, not a file", p.AnsibleConfig)
	}

	// os.Stat follows the final link itself; EvalSymlinks additionally resolves
	// every link on the way, including parent directories.
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", fmt.Errorf("ansible config %q can not be resolved: %w", p.AnsibleConfig, err)
	}

	rel, err := filepath.Rel(realRoot, realTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("ansible config %q points outside the repository", p.AnsibleConfig)
	}

	return realTarget, nil
}

const ansibleConfigTimeout = 30 * time.Second

// CallbackPluginPaths asks Ansible where it would look for callback plugins
// with this environment, so ansible.cfg and its defaults are read by Ansible itself.
func (p AnsiblePlaybook) CallbackPluginPaths(environmentVars []string) ([]string, error) {
	// Verbose and debug output of the task would go to stdout and break the JSON
	quiet := append(slices.Clone(environmentVars), "ANSIBLE_VERBOSITY=0", "ANSIBLE_DEBUG=0")
	cmd, err := p.makeCmd("ansible-config", []string{"dump", "--format", "json"}, quiet)
	if err != nil {
		return nil, err
	}

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.WaitDelay = 250 * time.Millisecond
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stopCh := make(chan struct{})
	timer := time.AfterFunc(ansibleConfigTimeout, func() { close(stopCh) })
	defer timer.Stop()
	if err := waitCommand(cmd, stopCh, p.Logger); err != nil {
		return nil, err
	}

	var settings []struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(out.Bytes(), &settings); err != nil {
		return nil, err
	}

	for _, setting := range settings {
		if setting.Name == "DEFAULT_CALLBACK_PLUGIN_PATH" {
			var paths []string
			err := json.Unmarshal(setting.Value, &paths)
			return paths, err
		}
	}

	return nil, errors.New("ansible-config does not report the callback plugin path")
}

func (p AnsiblePlaybook) runCmd(command string, args []string, environmentVars []string) error {
	cmd, err := p.makeCmd(command, args, environmentVars)
	if err != nil {
		return err
	}

	finishLog := p.Logger.LogCmd(cmd)
	defer finishLog()
	return cmd.Run()
}

func (p AnsiblePlaybook) RunPlaybook(args []string, environmentVars []string, inputs map[string]string, stopCh <-chan struct{}) error {
	cmd, err := p.makeCmd("ansible-playbook", args, environmentVars)
	if err != nil {
		return err
	}

	cmd.WaitDelay = 250 * time.Millisecond
	finishLog := p.Logger.LogCmd(cmd)
	defer finishLog()

	// This is the last pre-run cancellation check. The check and pty.Start are
	// not atomic; if cancellation wins between them, waitCommand stops the process.
	select {
	case <-stopCh:
		return nil
	default:
	}

	ptmx, err := pty.Start(cmd)

	if err != nil {
		return err
	}

	go func() {

		b := make([]byte, 100)

		var e error

		for {
			var n int
			n, e = ptmx.Read(b)
			if e != nil {
				break
			}

			s := strings.TrimSpace(string(b[0:n]))

			for k, v := range inputs {
				if strings.HasPrefix(s, k) {
					_, _ = ptmx.WriteString(v + "\n")
				}
			}
		}

	}()

	defer func() { _ = ptmx.Close() }()
	err = waitCommand(cmd, stopCh, p.Logger)
	finishLog()
	if errors.Is(err, exec.ErrWaitDelay) {
		p.Logger.Logf("Ansible command output draining exceeded %s and was stopped", cmd.WaitDelay)
		return nil
	}
	return err
}

func (p AnsiblePlaybook) RunGalaxy(args []string, environmentVars []string) error {
	return p.runCmd("ansible-galaxy", args, environmentVars)
}
