package syslogforward

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFormatRFC5424_ContainsIdentityAndOrdering(t *testing.T) {
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	e := Event{
		Kind:         EventKindOutput,
		ProjectID:    7,
		TaskID:       42,
		TemplateID:   9,
		TemplateName: "deploy",
		Username:     "alice",
		Seq:          3,
		Time:         at,
		Output:       "PLAY RECAP ok",
	}

	frame := formatRFC5424(e, "sem", "host.example", 4096)

	assert.True(t, strings.HasPrefix(frame, "<14>1 "), "facility user + info gives PRI 14: %s", frame)
	assert.Contains(t, frame, "2026-12-04T10:00:00Z")
	assert.Contains(t, frame, " host.example sem ")
	assert.Contains(t, frame, `project_id="7"`)
	assert.Contains(t, frame, `task_id="42"`)
	assert.Contains(t, frame, `template_id="9"`)
	assert.Contains(t, frame, `seq="3"`)
	assert.Contains(t, frame, `event="task_output"`)
	assert.Contains(t, frame, "user=alice PLAY RECAP ok")
}

func TestFormatRFC5424_TerminalSeverity(t *testing.T) {
	base := Event{Kind: EventKindTerminal, ProjectID: 1, TaskID: 1, Seq: 1, Time: time.Now()}

	tests := []struct {
		status string
		pri    string
	}{
		{"success", "<14>1"}, // info
		{"error", "<11>1"},   // err
		{"stopped", "<12>1"}, // warning
	}
	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			e := base
			e.Status = tt.status
			frame := formatRFC5424(e, "sem", "h", 4096)
			assert.True(t, strings.HasPrefix(frame, tt.pri), frame)
			assert.Contains(t, frame, `status="`+tt.status+`"`)
			assert.Contains(t, frame, `event="task_terminal"`)
			assert.Contains(t, frame, "finished with status "+tt.status)
		})
	}
}

func TestFormatRFC5424_TruncatesLongMessage(t *testing.T) {
	e := Event{
		Kind: EventKindOutput, ProjectID: 1, TaskID: 1, Seq: 1,
		Time:   time.Now(),
		Output: strings.Repeat("a", 5000),
	}

	frame := formatRFC5424(e, "sem", "h", 100)
	// The MSG section is capped; the structured header is intact.
	assert.Contains(t, frame, `task_id="1"`)
	assert.LessOrEqual(t, len(frame), 400)
}

func TestTruncateUTF8_DoesNotSplitRune(t *testing.T) {
	// "é" is a two-byte rune; cutting at an odd boundary must not emit a
	// continuation byte.
	out := truncateUTF8("abcééé", 5)
	assert.True(t, strings.HasSuffix(out, "é") || out == "abc")
	assert.True(t, utf8Valid(out))
}

func TestFormatRFC5424_StructureFollowsSpec(t *testing.T) {
	e := Event{
		Kind: EventKindOutput, ProjectID: 1, TaskID: 2, TemplateID: 3, Seq: 1,
		Time:   time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Output: "hello",
	}
	frame := formatRFC5424(e, "app", "host", 4096)

	// RFC 5424: <PRI>VERSION SP TIMESTAMP SP HOSTNAME SP APP-NAME SP PROCID SP MSGID SP SD [SP MSG]
	parts := strings.SplitN(frame, " ", 7)
	require.Len(t, parts, 7)
	assert.True(t, strings.HasPrefix(parts[0], "<"))
	assert.Equal(t, "1", strings.TrimPrefix(parts[0], "<")[:1], "version 1 follows PRI")
	assert.Equal(t, "2026-01-02T03:04:05Z", parts[1])
	assert.Equal(t, "host", parts[2])
	assert.Equal(t, "app", parts[3])
	assert.NotEmpty(t, parts[4]) // PROCID
	assert.Equal(t, "-", parts[5]) // MSGID unused
	assert.True(t, strings.HasPrefix(parts[6], "["), "structured data present")
}

func TestRedactor_MasksKnownSecretsAndURLCredentials(t *testing.T) {
	r := newRedactor([]string{"supersecretvalue", "short", "", "supersecretvalue"})

	masked := r.mask("token=supersecretvalue printed here")
	assert.Contains(t, masked, redactionMarker)
	assert.NotContains(t, masked, "supersecretvalue")

	withURL := r.mask("git clone https://deploy:hunter2@git.example/repo.git")
	assert.Contains(t, withURL, redactionMarker+"@")
	assert.NotContains(t, withURL, "hunter2")
}

func TestRedactor_NilIsPassthrough(t *testing.T) {
	var r *redactor
	assert.Equal(t, "unchanged", r.mask("unchanged"))
}

func TestRedactorCache_Lifecycle(t *testing.T) {
	cache := newRedactorCache()
	r := newRedactor([]string{"abcdef"})

	cache.set(5, r)
	assert.Same(t, r, cache.get(5))
	assert.Nil(t, cache.get(6))

	cache.delete(5)
	assert.Nil(t, cache.get(5))
}

func TestRetryBackoff_BoundedAndPositive(t *testing.T) {
	base := time.Second
	values := []time.Duration{
		retryBackoff(0, base),
		retryBackoff(1, base),
		retryBackoff(5, base),
		retryBackoff(50, base),
	}
	for _, d := range values {
		assert.Greater(t, d, time.Duration(0))
		assert.LessOrEqual(t, d, 30*time.Second)
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == '�' {
			return false
		}
	}
	return true
}
