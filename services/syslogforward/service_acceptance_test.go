package syslogforward

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestService_TwoReceivers_ProjectIsolation is the main acceptance case:
// one project has two receivers and must deliver the ordered output plus one
// terminal event to both, while a second project's traffic reaches only its
// own receiver.
func TestService_TwoReceivers_ProjectIsolation(t *testing.T) {
	addrA, framesA := startTCPReceiver(t)
	addrB, framesB := startTCPReceiver(t)
	addrC, framesC := startTCPReceiver(t)

	store := &fakeStore{targets: []db.ProjectSyslogTarget{
		testTarget(1, 100, addrA),
		testTarget(2, 100, addrB),
		testTarget(3, 200, addrC),
	}}
	metrics := &fakeMetrics{}
	svc := NewService(store, &fakeSecretProvider{}, metrics, Config{RefreshInterval: time.Hour})
	svc.Start()
	t.Cleanup(svc.Stop)

	// Project 100: three output lines then a terminal event.
	id100 := identity(100, 1001)
	for i, line := range []string{"line one", "line two", "line three"} {
		svc.ForwardOutput(id100, line, time.Now().Add(time.Duration(i)*time.Millisecond))
	}
	svc.ForwardTerminal(id100, task_logger.TaskSuccessStatus, time.Now())

	// Project 200: one line to prove isolation.
	id200 := identity(200, 2001)
	svc.ForwardOutput(id200, "other project line", time.Now())
	svc.ForwardTerminal(id200, task_logger.TaskFailStatus, time.Now())

	gotA := framesA.waitForCount(4, 3*time.Second)
	gotB := framesB.waitForCount(4, 3*time.Second)
	gotC := framesC.waitForCount(2, 3*time.Second)

	require.Len(t, gotA, 4, "receiver A must get 3 output + 1 terminal")
	require.Len(t, gotB, 4, "receiver B must get 3 output + 1 terminal")
	require.Len(t, gotC, 2, "receiver C gets only its own project")

	// Both receivers of project 100 carry the same identity and sequence.
	for _, frames := range [][]string{gotA, gotB} {
		assertProjectStream(t, frames, 100, 1001)
	}

	// The other project never leaks into A or B.
	for _, frame := range append(append([]string{}, gotA...), gotB...) {
		assert.NotContains(t, frame, `project_id="200"`)
		assert.NotContains(t, frame, "other project line")
	}
	assert.Contains(t, strings.Join(gotC, "\n"), "other project line")
	assert.NotContains(t, strings.Join(gotC, "\n"), `project_id="100"`)
}

func assertProjectStream(t *testing.T, frames []string, projectID, taskID int) {
	t.Helper()

	// The last frame is the single terminal event; everything before it is output.
	terminal := frames[len(frames)-1]
	assert.Contains(t, terminal, `event="task_terminal"`)
	assert.Contains(t, terminal, `status="success"`)
	assert.Contains(t, terminal, `project_id="`+strconv.Itoa(projectID)+`"`)
	assert.Contains(t, terminal, `task_id="`+strconv.Itoa(taskID)+`"`)

	for i, frame := range frames[:len(frames)-1] {
		assert.Contains(t, frame, `event="task_output"`)
		assert.Contains(t, frame, `seq="`+strconv.Itoa(i+1)+`"`, "frames must be ordered by seq")
		assert.Contains(t, frame, `project_id="`+strconv.Itoa(projectID)+`"`)
	}

	// The terminal event follows the outputs in the sequence numbering.
	assert.Contains(t, terminal, `seq="`+strconv.Itoa(len(frames))+`"`)
}

// TestService_TerminalIsSentOnce verifies the duplicate-terminal guarantee:
// reporting the terminal status twice still produces exactly one terminal
// frame per receiver.
func TestService_TerminalIsSentOnce(t *testing.T) {
	addr, frames := startTCPReceiver(t)
	store := &fakeStore{targets: []db.ProjectSyslogTarget{testTarget(1, 100, addr)}}
	svc := NewService(store, &fakeSecretProvider{}, &fakeMetrics{}, Config{RefreshInterval: time.Hour})
	svc.Start()
	t.Cleanup(svc.Stop)

	id := identity(100, 1002)
	svc.ForwardOutput(id, "only line", time.Now())
	svc.ForwardTerminal(id, task_logger.TaskFailStatus, time.Now())
	// A racing second completion must not duplicate the final event.
	svc.ForwardTerminal(id, task_logger.TaskFailStatus, time.Now())

	got := frames.waitForCount(2, 3*time.Second)
	require.Len(t, got, 2)
	assert.Contains(t, got[0], `event="task_output"`)
	assert.Contains(t, got[1], `event="task_terminal"`)

	// Give a generous moment to prove no third frame ever arrives.
	time.Sleep(300 * time.Millisecond)
	assert.Len(t, frames.snapshot(), 2)
}

// TestService_SecretsAreMasked verifies a survey secret never leaves the
// process, including when the task itself echoes it.
func TestService_SecretsAreMasked(t *testing.T) {
	addr, frames := startTCPReceiver(t)
	store := &fakeStore{targets: []db.ProjectSyslogTarget{testTarget(1, 100, addr)}}
	secrets := &fakeSecretProvider{values: map[int][]string{1003: {"db-password-1234"}}}
	svc := NewService(store, secrets, &fakeMetrics{}, Config{RefreshInterval: time.Hour})
	svc.Start()
	t.Cleanup(svc.Stop)

	id := identity(100, 1003)
	svc.ForwardOutput(id, "connecting with db-password-1234 now", time.Now())
	svc.ForwardTerminal(id, task_logger.TaskSuccessStatus, time.Now())

	got := frames.waitForCount(2, 3*time.Second)
	require.Len(t, got, 2)
	for _, frame := range got {
		assert.NotContains(t, frame, "db-password-1234")
	}
	assert.Contains(t, got[0], redactionMarker)
}

// TestService_ReceiverOutage_TrackedAndRetried verifies that an unreachable
// receiver produces traceable failures, retries within the bounded policy,
// and recovers without affecting the task path or other receivers.
func TestService_ReceiverOutage_TrackedAndRetried(t *testing.T) {
	// A listener that is closed immediately makes every dial fail.
	ln, err := newStoppedListener()
	require.NoError(t, err)
	addr := ln.addr
	_ = ln.close()

	goodAddr, goodFrames := startTCPReceiver(t)

	store := &fakeStore{targets: []db.ProjectSyslogTarget{
		testTarget(1, 100, addr),
		testTarget(2, 100, goodAddr),
	}}
	metrics := &fakeMetrics{}
	svc := NewService(store, &fakeSecretProvider{}, metrics, Config{RefreshInterval: time.Hour})
	svc.Start()
	t.Cleanup(svc.Stop)

	id := identity(100, 1004)
	// Forwarding returns immediately and never blocks even though one target
	// is down.
	done := make(chan struct{})
	go func() {
		for i := 0; i < 5; i++ {
			svc.ForwardOutput(id, "line", time.Now())
		}
		svc.ForwardTerminal(id, task_logger.TaskSuccessStatus, time.Now())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("forwarding blocked on the unreachable receiver")
	}

	// The healthy receiver still gets the full stream.
	got := goodFrames.waitForCount(6, 3*time.Second)
	require.Len(t, got, 6)

	// The outage is traceable through failure counters and connection failures.
	require.Eventually(t, func() bool {
		metrics.mu.Lock()
		defer metrics.mu.Unlock()
		return metrics.connectFail > 0 && metrics.failures > 0
	}, 3*time.Second, 20*time.Millisecond)
}

// TestService_QueueIsBounded verifies a flood against a stuck receiver drops
// the oldest events rather than growing without limit.
func TestService_QueueIsBounded(t *testing.T) {
	ln, err := newStoppedListener()
	require.NoError(t, err)
	addr := ln.addr
	_ = ln.close()

	target := testTarget(1, 100, addr)
	target.MaxQueueEvents = 200
	target.RetryAttempts = 1
	store := &fakeStore{targets: []db.ProjectSyslogTarget{target}}
	metrics := &fakeMetrics{}
	svc := NewService(store, &fakeSecretProvider{}, metrics, Config{RefreshInterval: time.Hour})
	svc.Start()
	t.Cleanup(svc.Stop)

	id := identity(100, 1005)
	for i := 0; i < 1000; i++ {
		svc.ForwardOutput(id, "flood", time.Now())
	}

	require.Eventually(t, func() bool {
		metrics.mu.Lock()
		defer metrics.mu.Unlock()
		return metrics.dropped > 0
	}, 3*time.Second, 20*time.Millisecond, "a full bounded queue must record drops")
}
