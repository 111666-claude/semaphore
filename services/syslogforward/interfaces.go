package syslogforward

import "github.com/semaphoreui/semaphore/db"

// SecretProvider returns the plaintext secrets of one task, so the forwarder
// can mask them before a line leaves the process. The implementation reads
// the task-bound survey-secret key and the decrypted environment secrets; it
// never returns a secret to the API. A lookup error or an empty result is
// non-fatal: the backstop URL-credential masking still applies.
type SecretProvider interface {
	TaskSecretValues(projectID int, taskID int) ([]string, error)
}

// Store is the subset of db.Store the forwarding service needs. Keeping it
// narrow makes the service testable with an in-memory fake.
type Store interface {
	GetEnabledSyslogTargets(projectID int) ([]db.ProjectSyslogTarget, error)
	// GetAllEnabledSyslogTargets returns every enabled target across every
	// project, for the periodic worker refresh.
	GetAllEnabledSyslogTargets() ([]db.ProjectSyslogTarget, error)
}

// TaskIdentity is the immutable identity of a task used to label a forwarded
// message. It is passed by value and contains no secret material.
type TaskIdentity struct {
	ID           int
	ProjectID    int
	TemplateID   int
	TemplateName string
	Username     string
	Alias        string
}
