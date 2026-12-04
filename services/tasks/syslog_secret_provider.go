package tasks

import (
	"encoding/json"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/services/server"
	"github.com/semaphoreui/semaphore/services/syslogforward"
)

// taskSecretProvider resolves the plaintext secret values of one task for the
// syslog forwarder, so they can be masked in the forwarded output. It reads
// the same two sources a task receives secrets from: the task-bound survey
// secrets and every environment attached to the task's template. Values are
// returned to the forwarder only and never written to a log or an API
// response.
type taskSecretProvider struct {
	store             db.Store
	encryptionService server.AccessKeyEncryptionService
}

func NewTaskSecretProvider(store db.Store, encryptionService server.AccessKeyEncryptionService) syslogforward.SecretProvider {
	return &taskSecretProvider{store: store, encryptionService: encryptionService}
}

var _ syslogforward.SecretProvider = (*taskSecretProvider)(nil)

// TaskSecretValues implements syslogforward.SecretProvider. A lookup error is
// returned to the caller, which keeps the URL-credential backstop active and
// does not stop forwarding.
func (p *taskSecretProvider) TaskSecretValues(projectID int, taskID int) ([]string, error) {
	values := make([]string, 0)

	// Survey secrets: the task-bound, expiring access key holding the secret
	// answers as a JSON object of name -> value.
	if raw, err := p.encryptionService.GetTaskSurveySecrets(projectID, taskID); err == nil && raw != "" {
		var survey map[string]any
		if jErr := json.Unmarshal([]byte(raw), &survey); jErr == nil {
			for _, v := range survey {
				if s, ok := v.(string); ok && s != "" {
					values = append(values, s)
				}
			}
		}
	} else if err != nil {
		return nil, err
	}

	task, err := p.store.GetTask(projectID, taskID)
	if err != nil {
		return nil, err
	}

	template, err := p.store.GetTemplate(projectID, task.TemplateID)
	if err != nil {
		return nil, err
	}

	// Environment secrets: decrypt each attached environment and collect the
	// secret side of every entry. FillEnvironmentSecrets populates
	// Environment.Secrets with the plaintext in memory only.
	seen := make(map[string]struct{})
	add := func(v string) {
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		values = append(values, v)
	}

	for _, envID := range template.EnvironmentIDs {
		env, envErr := p.store.GetEnvironment(projectID, envID)
		if envErr != nil {
			return nil, envErr
		}
		if fillErr := p.encryptionService.FillEnvironmentSecrets(&env, true); fillErr != nil {
			return nil, fillErr
		}
		for _, secret := range env.Secrets {
			add(secret.Secret)
		}
	}

	return values, nil
}
