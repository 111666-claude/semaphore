package syslogforward

import (
	"regexp"
	"sort"
	"strings"
	"sync"
)

// minMaskedSecretLength avoids masking short or empty strings: a one-byte
// value would redact common punctuation and produce an unreadable stream.
const minMaskedSecretLength = 4

// redactionMarker replaces a secret value in an output line. It is a fixed
// token, so the SIEM sees that a secret was present but never its value.
const redactionMarker = "***"

// urlCredentialRE matches credentials embedded in a URL
// (scheme://user:password@host), which tools sometimes echo on the command
// line. It is the backstop for secrets the task process prints itself:
// Semaphore never puts credentials in a task log, but a playbook can.
var urlCredentialRE = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/@:\s]+:[^/@\s]+@`)

// redactor holds the plaintext secrets of one task and masks them in every
// output line before it leaves the process. A redactor is created lazily on
// the first line of a task and dropped when the task reaches its terminal
// event, so secret material never outlives the run in memory.
type redactor struct {
	// values are sorted longest-first so an overlap masks the longer secret.
	values []string
}

func newRedactor(secretValues []string) *redactor {
	seen := make(map[string]struct{}, len(secretValues))
	values := make([]string, 0, len(secretValues))
	for _, v := range secretValues {
		if len(v) < minMaskedSecretLength {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		values = append(values, v)
	}
	sort.Slice(values, func(i, j int) bool {
		return len(values[i]) > len(values[j])
	})
	return &redactor{values: values}
}

// mask returns line with every known secret value and every embedded URL
// credential replaced. It is safe for concurrent use because the value list
// is immutable after construction.
func (r *redactor) mask(line string) string {
	if r == nil {
		return line
	}
	for _, secret := range r.values {
		line = strings.ReplaceAll(line, secret, redactionMarker)
	}
	return urlCredentialRE.ReplaceAllString(line, "${1}"+redactionMarker+"@")
}

// redactorCache keeps one redactor per running task. The map is keyed by
// task ID and shared across all targets of the project the task belongs to.
type redactorCache struct {
	mu       sync.RWMutex
	redators map[int]*redactor
}

func newRedactorCache() *redactorCache {
	return &redactorCache{redators: make(map[int]*redactor)}
}

func (c *redactorCache) set(taskID int, r *redactor) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.redators[taskID] = r
}

func (c *redactorCache) get(taskID int) *redactor {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.redators[taskID]
}

// delete drops the task's secrets. Called once, from the terminal event path.
func (c *redactorCache) delete(taskID int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.redators, taskID)
}
