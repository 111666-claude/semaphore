package syslogforward

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// EventKind distinguishes task output lines from the single terminal event
// of a task, so the receiver can tell the final status apart from output.
type EventKind string

const (
	EventKindOutput   EventKind = "task_output"
	EventKindTerminal EventKind = "task_terminal"
)

// Event is one syslog message queued for one target. The same output line is
// copied once per target that receives it; events never share mutable state.
type Event struct {
	Kind EventKind

	ProjectID  int
	TaskID     int
	TemplateID int
	// TemplateName and Username identify the task for a human reading the SIEM.
	TemplateName string
	Username     string
	Alias        string

	// Seq orders the messages of one task, starting at 1.
	Seq int64
	// Time is the original output time (runner-supplied for remote tasks),
	// not the send time.
	Time time.Time

	// Output holds the line (EventKindOutput) or the terminal status (EventKindTerminal).
	Output string
	// Status is set only on the terminal event.
	Status string
}

// RFC 5424 facility user(1); severity informational(6) for output and
// error(3) for a failed task, warning(4) for a stopped one.
const (
	facilityUser = 1
	sevInfo      = 6
	sevError     = 3
	sevWarning   = 4
)

func (e Event) severity() int {
	if e.Kind != EventKindTerminal {
		return sevInfo
	}
	switch e.Status {
	case "error":
		return sevError
	case "stopped":
		return sevWarning
	default:
		return sevInfo
	}
}

// formatRFC5424 renders the event as one RFC 5424 datagram. Structured data
// carries the stable task identity; the human-readable text is the output
// line or a terminal summary. maxLineBytes truncates the MSG section.
func formatRFC5424(e Event, tag, hostname string, maxLineBytes int) string {
	pri := facilityUser*8 + e.severity()

	sdParams := []string{
		`project_id="` + strconv.Itoa(e.ProjectID) + `"`,
		`task_id="` + strconv.Itoa(e.TaskID) + `"`,
		`template_id="` + strconv.Itoa(e.TemplateID) + `"`,
		`seq="` + strconv.FormatInt(e.Seq, 10) + `"`,
		`event="` + string(e.Kind) + `"`,
	}
	if e.Status != "" {
		sdParams = append(sdParams, `status="`+e.Status+`"`)
	}
	if e.Alias != "" {
		sdParams = append(sdParams, `alias="`+escapeSD(e.Alias)+`"`)
	}
	structuredData := "[" + escapeSDParamID(tag) + "@0 " + strings.Join(sdParams, " ") + "]"

	msg := e.Output
	if e.Kind == EventKindTerminal {
		msg = "task " + strconv.Itoa(e.TaskID) + " finished with status " + e.Status
		if e.TemplateName != "" {
			msg += " (" + e.TemplateName + ")"
		}
	}
	msg = truncateUTF8(msg, maxLineBytes)
	if e.Username != "" {
		// Username is part of the structured identity rather than free text,
		// but RFC 5424 MSG is UTF-8; keep it printable.
		msg = fmt.Sprintf("user=%s %s", e.Username, msg)
	}

	return fmt.Sprintf("<%d>1 %s %s %s %d - %s %s",
		pri,
		e.Time.UTC().Format(time.RFC3339Nano),
		hostname,
		escapeHeader(tag),
		os.Getpid(),
		structuredData,
		msg,
	)
}

// escapeSD escapes a structured-data PARAM-VALUE.
func escapeSD(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `"`, `\"`)
	v = strings.ReplaceAll(v, `]`, `\]`)
	return v
}

// escapeSDParamID strips characters an SD-ID / APP-NAME may not contain.
func escapeSDParamID(v string) string {
	v = strings.ReplaceAll(v, `\`, "")
	v = strings.ReplaceAll(v, `"`, "")
	v = strings.ReplaceAll(v, `]`, "")
	v = strings.ReplaceAll(v, " ", "")
	if v == "" {
		return "semaphore"
	}
	return v
}

// escapeHeader keeps APP-NAME inside the RFC 5424 printable-ASCII header set.
func escapeHeader(v string) string {
	if v == "" {
		return "semaphore"
	}
	var b strings.Builder
	for _, r := range v {
		if r >= '!' && r <= '~' && r != ' ' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "semaphore"
	}
	return b.String()
}

// truncateUTF8 shortens s to at most n bytes without splitting a UTF-8 rune.
func truncateUTF8(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}
	return string(bytes.ToValidUTF8([]byte(s[:cut]), []byte("")))
}

func utf8RuneStart(b byte) bool {
	// A continuation byte has the two high bits 10; anything else starts a rune.
	return b&0b11000000 != 0b10000000
}
