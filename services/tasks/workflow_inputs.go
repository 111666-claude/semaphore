package tasks

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
)

// WorkflowOutputsDocument is the shape a task's outputs are stored in on
// task.artifacts (the "values"/"skipped" document). Only Values is consumed
// here; Skipped names never reach a downstream task.
type WorkflowOutputsDocument struct {
	Values  map[string]any            `json:"values"`
	Skipped map[string]string         `json:"skipped,omitempty"`
}

// WorkflowInputResolution is the result of collecting the outputs of every
// successful upstream task of one workflow run, merged with a deterministic
// precedence. It is the data a downstream task receives as extra vars.
type WorkflowInputResolution struct {
	// Values maps every output name to the value that won the merge. Values
	// are data, never code: callers pass them through the !unsafe extra-vars
	// file, never evaluate them.
	Values map[string]any
	// Sensitive lists output names whose producer declared them sensitive in
	// the stored document (an optional, forward-compatible field; the current
	// open-source build writes no such document itself). No log line ever
	// prints a value regardless of this list; the flag only adds a label.
	Sensitive map[string]bool
	// Sources names, per output, the task id whose value won and the task ids
	// that lost, for a task-log line that never prints a value.
	Sources map[string]WorkflowInputSource
}

// WorkflowInputSource records the deterministic outcome of a fan-in merge for
// one output name.
type WorkflowInputSource struct {
	WinnerTaskID int
	LoserTaskIDs []int
}

// maxWorkflowInputValueBytes bounds a single delivered value, measured as
// compact JSON. A value ends up in an extra-vars file rather than on the
// command line, but an unbounded value would still let one task exhaust the
// disk or memory of every downstream task of the run.
const maxWorkflowInputValueBytes = 32 * 1024

// maxWorkflowInputTotalBytes bounds the total size of the values delivered to
// one task, measured as compact JSON of the merged map.
const maxWorkflowInputTotalBytes = 256 * 1024

// ResolveWorkflowInputs collects the outputs of the successful upstream tasks
// of one workflow run and merges them into one extra-vars document.
//
// The merge rules are fixed so a run gives the same result on every node of an
// HA cluster and on every re-run:
//
//   - Only tasks of the given run that already finished with the success
//     status contribute. A failed, stopped, waiting or running task contributes
//     nothing; so does a task belonging to another run — the run id scopes the
//     whole query, values never cross between runs or between a run and its
//     re-run.
//   - The current task's own outputs are never fed back to itself.
//   - Tasks are visited in ascending task id order (their creation order).
//     Outputs of a lower-id task are applied first, so on a duplicate name the
//     higher-id task — the one created later — wins. The winner is therefore a
//     property of the data, never of which goroutine or HA node observed the
//     completions first.
//   - A value that is null, cannot be encoded, or is over
//     maxWorkflowInputValueBytes on its own is skipped with a note; a merged
//     document over maxWorkflowInputTotalBytes fails resolution instead of
//     being silently truncated.
//
// The returned note lines name tasks and output keys, never values: a value
// may be sensitive and the ordinary task log is not a secret channel.
func ResolveWorkflowInputs(runTasks []db.TaskWithTpl, currentTaskID int) (resolution WorkflowInputResolution, notes []string, err error) {
	resolution = WorkflowInputResolution{
		Values:    map[string]any{},
		Sensitive: map[string]bool{},
		Sources:   map[string]WorkflowInputSource{},
	}

	upstream := make([]db.TaskWithTpl, 0, len(runTasks))
	for _, candidate := range runTasks {
		if candidate.ID == currentTaskID {
			continue
		}
		if candidate.Status != task_logger.TaskSuccessStatus {
			continue
		}
		if candidate.Artifacts == nil || *candidate.Artifacts == "" {
			continue
		}
		upstream = append(upstream, candidate)
	}

	if len(upstream) == 0 {
		return
	}

	// Ascending id = creation order; the highest id that carries a name wins.
	sort.Slice(upstream, func(i, j int) bool { return upstream[i].ID < upstream[j].ID })

	for _, task := range upstream {
		document, parseNotes, parseErr := parseWorkflowOutputsDocument(*task.Artifacts)
		notes = append(notes, parseNotes...)
		if parseErr != nil {
			notes = append(notes, fmt.Sprintf(
				"Workflow inputs: task #%d stored an unreadable outputs document, its outputs were ignored: %s",
				task.ID, parseErr.Error()))
			continue
		}

		names := make([]string, 0, len(document.Values))
		for name := range document.Values {
			names = append(names, name)
		}
		sort.Strings(names)

		for _, name := range names {
			value := document.Values[name]

			if value == nil {
				notes = append(notes, fmt.Sprintf(
					"Workflow inputs: output %q of task #%d is null, ignored", name, task.ID))
				continue
			}

			if oversized, sizeErr := valueOverLimit(value); oversized || sizeErr != nil {
				if sizeErr != nil {
					notes = append(notes, fmt.Sprintf(
						"Workflow inputs: output %q of task #%d could not be encoded, ignored", name, task.ID))
				} else {
					notes = append(notes, fmt.Sprintf(
						"Workflow inputs: output %q of task #%d is over the %d-byte value limit, ignored",
						name, task.ID, maxWorkflowInputValueBytes))
				}
				continue
			}

			if previous, exists := resolution.Sources[name]; exists {
				// The newer (higher-id) task replaces the older winner.
				resolution.Sources[name] = WorkflowInputSource{
					WinnerTaskID: task.ID,
					LoserTaskIDs: append(append([]int{}, previous.LoserTaskIDs...), previous.WinnerTaskID),
				}
			} else {
				resolution.Sources[name] = WorkflowInputSource{WinnerTaskID: task.ID}
			}
			resolution.Values[name] = value
		}

		for _, name := range document.Sensitive {
			resolution.Sensitive[name] = true
		}
	}

	if total, totalErr := json.Marshal(resolution.Values); totalErr != nil {
		err = fmt.Errorf("workflow inputs could not be encoded: %w", totalErr)
		return
	} else if len(total) > maxWorkflowInputTotalBytes {
		err = fmt.Errorf(
			"workflow inputs are %d bytes, over the %d-byte limit for one task",
			len(total), maxWorkflowInputTotalBytes)
		return
	}

	return
}

// parsedWorkflowOutputs is the strict subset of the stored document the merge
// needs: values plus the names their producer marked sensitive. Pro may extend
// the document; unknown fields are ignored.
type parsedWorkflowOutputs struct {
	Values    map[string]any
	Sensitive []string
}

func parseWorkflowOutputsDocument(raw string) (parsed parsedWorkflowOutputs, notes []string, err error) {
	var document WorkflowOutputsDocument
	if err = json.Unmarshal([]byte(raw), &document); err != nil {
		return
	}
	if document.Values == nil {
		document.Values = map[string]any{}
	}
	parsed.Values = document.Values

	var envelope struct {
		Sensitive []string `json:"sensitive"`
	}
	if err = json.Unmarshal([]byte(raw), &envelope); err != nil {
		return
	}
	parsed.Sensitive = envelope.Sensitive
	return
}

func valueOverLimit(value any) (oversized bool, err error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	return len(encoded) > maxWorkflowInputValueBytes, nil
}

// WorkflowInputLogLines renders the resolution as task-log lines that state
// where every delivered value came from without printing the value itself. A
// sensitive output is labelled as such, and a fan-in conflict reports how many
// tasks lost the deterministic merge.
func WorkflowInputLogLines(resolution WorkflowInputResolution) []string {
	if len(resolution.Values) == 0 {
		return nil
	}

	names := make([]string, 0, len(resolution.Values))
	for name := range resolution.Values {
		names = append(names, name)
	}
	sort.Strings(names)

	lines := make([]string, 0, len(names)+1)
	lines = append(lines, fmt.Sprintf("Workflow inputs: %d output(s) of successful upstream tasks applied as extra vars", len(names)))

	for _, name := range names {
		source := resolution.Sources[name]
		line := fmt.Sprintf("Workflow inputs: %q taken from task #%d", name, source.WinnerTaskID)
		if len(source.LoserTaskIDs) > 0 {
			losers := make([]string, len(source.LoserTaskIDs))
			for i, id := range source.LoserTaskIDs {
				losers[i] = fmt.Sprintf("#%d", id)
			}
			line += fmt.Sprintf(" (task %s also produced it; the task created latest wins)", strings.Join(losers, ", #"))
		}
		if resolution.Sensitive[name] {
			line += " [sensitive]"
		}
		lines = append(lines, line)
	}

	return lines
}
